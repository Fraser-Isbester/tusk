//go:build e2e

package e2e

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files under testdata/")

// mask rewrites dynamic text from run to run while keeping the column width of
// the match plus its trailing blanks so subsequent columns stay aligned.
type mask struct {
	re   *regexp.Regexp
	with string
}

var masks = []mask{
	// Wall-clock timestamps: 14:23:05.
	{regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`), "~time"},
	// Sub-second durations: 12.3ms, 450ms, 120us.
	{regexp.MustCompile(`\b\d+(?:\.\d+)?(?:ms|us|µs|ns)\b`), "~dur"},
	// Ages and durations: 5s, 45.2s, 1m23s, 2h10m, 4d6h.
	{regexp.MustCompile(`\b\d+(?:\.\d+)?[smhd](?:\d+[smhd])*\b`), "~age"},
	// Throughput rates: 457/s.
	{regexp.MustCompile(`\b\d+(?:\.\d+)?/s\b`), "~tps"},
	// Percentages: 99.33%.
	{regexp.MustCompile(`\b\d+\.\d+%`), "~pct"},
	// Temporary paths.
	{regexp.MustCompile(`/(?:var/folders|tmp|private)/[^\s│┌┐└┘─]+`), "/tmp/~"},
}

// Normalize makes a captured terminal screen comparable across runs by masking
// dynamic values (wall-clock times, durations/ages, temp paths) while preserving
// column alignment, and stripping trailing spaces on each line.
func Normalize(screen string) string {
	lines := strings.Split(screen, "\n")
	for i, l := range lines {
		for _, m := range masks {
			l = padMask(m, l)
		}
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

// padMask replaces each match and the blanks immediately following it with the
// mask token padded with spaces to preserve the original rune width.
func padMask(m mask, line string) string {
	idx := m.re.FindAllStringIndex(line, -1)
	if len(idx) == 0 {
		return line
	}
	var b strings.Builder
	last := 0
	for _, loc := range idx {
		start, end := loc[0], loc[1]
		for end < len(line) && line[end] == ' ' {
			end++
		}
		b.WriteString(line[last:start])
		span := len([]rune(line[start:end]))
		b.WriteString(m.with)
		if pad := span - len([]rune(m.with)); pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		} else if end < len(line) {
			b.WriteString(" ")
		}
		last = end
	}
	b.WriteString(line[last:])
	return b.String()
}

// AssertGolden compares actual (normalized) against testdata/<name>.golden.
// When -update is passed, it writes actual to the golden file instead.
func AssertGolden(t *testing.T, name, actual string) {
	t.Helper()

	path := goldenPath(name)
	got := Normalize(actual)
	if *updateGolden {
		writeGoldenFile(t, path, got)
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("e2e: unable to read golden file %s (run with -update to create it): %v", path, err)
	}
	want := string(raw)
	if got != want {
		t.Fatalf("e2e: screen differs from %s (-want +got):\n%s", path, lineDiff(want, got))
	}
}

// Golden polls the harness screen until its normalized form matches
// testdata/<name>.golden (or settles when -update is set).
func (h *Harness) Golden(name string, timeout ...time.Duration) {
	h.t.Helper()

	path := goldenPath(name)
	limit := limitOf(timeout)
	if *updateGolden {
		h.writeSettledGolden(path, limit)
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatalf("e2e: unable to read golden file %s (run with -update to create it): %v", path, err)
	}
	want := string(raw)

	deadline := time.Now().Add(limit)
	var got string
	for {
		got = Normalize(h.Screen())
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(pollEvery)
	}
	h.t.Fatalf("e2e: screen differs from %s after %s (-want +got):\n%s", path, limit, lineDiff(want, got))
}

func (h *Harness) writeSettledGolden(path string, limit time.Duration) {
	h.t.Helper()

	var prev string
	stable := 0
	deadline := time.Now().Add(limit)
	for stable < 5 {
		cur := Normalize(h.Screen())
		if cur != "\n" && cur == prev {
			stable++
		} else {
			prev, stable = cur, 0
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("e2e: screen never settled for %s, last:\n%s", path, cur)
		}
		time.Sleep(100 * time.Millisecond)
	}
	writeGoldenFile(h.t, path, prev)
}

func goldenPath(name string) string {
	if !strings.HasSuffix(name, ".golden") {
		name += ".golden"
	}
	return filepath.Join("testdata", name)
}

func writeGoldenFile(t testing.TB, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("e2e: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("e2e: %v", err)
	}
	t.Logf("e2e: wrote %s", path)
}

func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := range max(len(w), len(g)) {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl == gl {
			continue
		}
		fmt.Fprintf(&b, "line %d:\n-%s\n+%s\n", i+1, wl, gl)
	}
	return b.String()
}
