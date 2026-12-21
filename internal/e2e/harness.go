//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	// DefaultTimeout bounds every wait in the e2e harness.
	DefaultTimeout = 15 * time.Second

	defaultCols = 140
	defaultRows = 40
	pollEvery   = 25 * time.Millisecond
	tmuxSession = "tusk"
)

// Options configures a tusk PTY harness.
type Options struct {
	// Args passed to tusk. Defaults to ["--demo"] when empty.
	Args []string
	// Env overrides or adds environment variables for the tusk process.
	Env map[string]string
	// Cols and Rows size the PTY. Defaults to 140x40.
	Cols, Rows int
}

// Harness runs tusk inside a sized tmux PTY and provides helpers to drive it
// and capture rendered screens.
type Harness struct {
	Dir string

	t       testing.TB
	sock    string
	cols    int
	rows    int
	stopped atomic.Bool
}

var (
	seq atomic.Int64

	buildOnce sync.Once
	buildDir  string
	binary    string
	buildErr  error
)

// Main runs the package tests and removes the temporary compiled tusk binary.
func Main(m *testing.M) int {
	code := m.Run()
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
	return code
}

// tuskBinary compiles ./cmd/tusk once per test process unless E2E_TUSK_BIN is set.
func tuskBinary(t testing.TB) string {
	t.Helper()

	buildOnce.Do(func() {
		if p := os.Getenv("E2E_TUSK_BIN"); p != "" {
			binary = p
			return
		}
		_, file, _, _ := runtime.Caller(0)
		root := filepath.Join(filepath.Dir(file), "..", "..")
		buildDir, buildErr = os.MkdirTemp("", "tusk-e2e-bin-")
		if buildErr != nil {
			return
		}
		binary = filepath.Join(buildDir, "tusk")
		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "./cmd/tusk")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("unable to build tusk: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("e2e: %v", buildErr)
	}
	return binary
}

// Start launches tusk in a sized PTY. Close is registered via t.Cleanup.
func Start(t testing.TB, opts Options) *Harness {
	t.Helper()

	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("e2e: tmux is not installed, install it to run the end-to-end tests")
	}
	bin := tuskBinary(t)

	cols, rows := opts.Cols, opts.Rows
	if cols == 0 {
		cols = defaultCols
	}
	if rows == 0 {
		rows = defaultRows
	}
	args := opts.Args
	if len(args) == 0 {
		args = []string{"--demo"}
	}

	dir, err := os.MkdirTemp("", "tusk-e2e-")
	if err != nil {
		t.Fatalf("e2e: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	for _, d := range []string{"home", "xdg/config", "xdg/data", "xdg/state"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			t.Fatalf("e2e: %v", err)
		}
	}

	h := &Harness{
		Dir:  dir,
		t:    t,
		sock: fmt.Sprintf("tusk-e2e-%d-%d", os.Getpid(), seq.Add(1)),
		cols: cols,
		rows: rows,
	}
	t.Cleanup(h.Close)

	if err := os.WriteFile(
		filepath.Join(dir, "tmux.conf"),
		[]byte("set -g status off\nset -g remain-on-exit on\nset -g history-limit 2000\n"),
		0o600,
	); err != nil {
		t.Fatalf("e2e: %v", err)
	}

	tmuxArgs := []string{
		"new-session", "-d", "-s", tmuxSession,
		"-x", strconv.Itoa(h.cols), "-y", strconv.Itoa(h.rows),
		"--", "sh", "-c", `status=$1; shift; env "$@"; echo $? > "$status"`,
		"sh", filepath.Join(h.Dir, "status"),
	}
	tmuxArgs = append(tmuxArgs, h.env(opts.Env)...)
	tmuxArgs = append(tmuxArgs, bin)
	tmuxArgs = append(tmuxArgs, args...)

	if out, err := h.tmux(tmuxArgs...); err != nil {
		t.Fatalf("e2e: unable to start tmux: %v\n%s", err, out)
	}
	return h
}

var credentialPrefixes = []string{"ANTHROPIC_", "OPENAI_", "GEMINI_", "GOOGLE_", "GCLOUD_", "CLOUDSDK_", "VERTEX_"}

func (h *Harness) env(overrides map[string]string) []string {
	env := map[string]string{
		"HOME":            filepath.Join(h.Dir, "home"),
		"XDG_CONFIG_HOME": filepath.Join(h.Dir, "xdg", "config"),
		"XDG_DATA_HOME":   filepath.Join(h.Dir, "xdg", "data"),
		"XDG_STATE_HOME":  filepath.Join(h.Dir, "xdg", "state"),
		"TERM":            "xterm-256color",
		"TUSK_NO_SPLASH":  "1",
		"LC_ALL":          "C.UTF-8",
		"TZ":              "UTC",
	}
	for k, v := range overrides {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := env[k]; !ok && isCredentialVar(k) {
			out = append(out, "-u", k)
		}
	}
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func isCredentialVar(name string) bool {
	for _, p := range credentialPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func (h *Harness) tmux(args ...string) (string, error) {
	full := append([]string{"-u", "-L", h.sock, "-f", filepath.Join(h.Dir, "tmux.conf")}, args...)
	cmd := exec.CommandContext(context.Background(), "tmux", full...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// Close quits tusk cleanly and tears down the tmux server. Safe to call more
// than once.
func (h *Harness) Close() {
	if !h.stopped.CompareAndSwap(false, true) {
		return
	}
	t := h.t
	t.Helper()

	dead, status := h.exitStatus()
	if !dead {
		dead, status = h.quit(5 * time.Second)
	}
	if t.Failed() {
		t.Logf("e2e: last screen (%dx%d):\n%s", h.cols, h.rows, h.Screen())
		if dead && status != "0" {
			t.Logf("e2e: tusk exited with status %s", status)
		}
	}
	_, _ = h.tmux("kill-server")
}

func (h *Harness) quit(timeout time.Duration) (dead bool, status string) {
	deadline := time.Now().Add(timeout)
	for next := time.Now(); time.Now().Before(deadline); time.Sleep(pollEvery) {
		if time.Now().After(next) && strings.TrimSpace(h.Screen()) != "" {
			_, _ = h.tmux("send-keys", "-t", tmuxSession, "C-c")
			next = time.Now().Add(400 * time.Millisecond)
		}
		if dead, status = h.exitStatus(); dead {
			return dead, status
		}
	}
	return false, ""
}

func (h *Harness) exitStatus() (dead bool, status string) {
	b, err := os.ReadFile(filepath.Join(h.Dir, "status"))
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return false, ""
	}
	return true, string(bytes.TrimSpace(b))
}

// Screen returns the current rendered terminal screen as plain text.
func (h *Harness) Screen() string {
	out, err := h.tmux("capture-pane", "-p", "-t", tmuxSession)
	if err != nil {
		return "<no screen: " + strings.TrimSpace(out) + ">"
	}
	return out
}

// Send sends literal text to tusk, pressing Enter for each newline.
func (h *Harness) Send(keys string) {
	h.t.Helper()

	lines := strings.Split(keys, "\n")
	for i, l := range lines {
		if l != "" {
			if out, err := h.tmux("send-keys", "-t", tmuxSession, "-l", "--", l); err != nil {
				h.t.Fatalf("e2e: unable to send keys %q: %v\n%s", l, err, out)
			}
		}
		if i < len(lines)-1 {
			h.Press("Enter")
		}
	}
}

var tmuxKeys = map[string]string{
	"backtab": "BTab", "enter": "Enter", "esc": "Escape", "escape": "Escape",
	"tab": "Tab", "space": "Space", "backspace": "BSpace", "delete": "DC",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"home": "Home", "end": "End", "pgup": "PageUp", "pgdn": "PageDown",
}

var fnKey = regexp.MustCompile(`^[Ff]([1-9]|1[012])$`)

// Press sends named keys such as "Enter", "Esc", "Tab", "Ctrl-Y", "Up".
func (h *Harness) Press(keys ...string) {
	h.t.Helper()

	for _, k := range keys {
		name, literal := translateKey(k)
		if name == "" {
			h.t.Fatalf("e2e: unknown key %q", k)
		}
		args := []string{"send-keys", "-t", tmuxSession}
		if literal {
			args = append(args, "-l", "--")
		}
		if out, err := h.tmux(append(args, name)...); err != nil {
			h.t.Fatalf("e2e: unable to press %q: %v\n%s", k, err, out)
		}
	}
}

func translateKey(k string) (name string, literal bool) {
	lower := strings.ToLower(k)
	switch {
	case tmuxKeys[lower] != "":
		return tmuxKeys[lower], false
	case fnKey.MatchString(k):
		return strings.ToUpper(k), false
	case strings.HasPrefix(lower, "ctrl-") && len(k) > 5:
		return "C-" + strings.ToLower(k[5:]), false
	case strings.HasPrefix(lower, "alt-") && len(k) > 4:
		return "M-" + k[4:], false
	case strings.HasPrefix(lower, "shift-") && len(k) == 7:
		return strings.ToUpper(k[6:]), true
	case len([]rune(k)) == 1:
		return k, true
	}
	return "", false
}

// WaitFor polls the screen until substr appears or timeout elapses.
func (h *Harness) WaitFor(substr string, timeout ...time.Duration) string {
	h.t.Helper()

	limit := limitOf(timeout)
	deadline := time.Now().Add(limit)
	for {
		s := h.Screen()
		if strings.Contains(s, substr) {
			return s
		}
		if dead, status := h.exitStatus(); dead {
			h.t.Fatalf("e2e: tusk exited with status %s while waiting for %q, screen:\n%s", status, substr, s)
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("e2e: timed out after %s waiting for %q, screen:\n%s", limit, substr, s)
		}
		time.Sleep(pollEvery)
	}
}

func limitOf(d []time.Duration) time.Duration {
	if len(d) > 0 {
		return d[0]
	}
	return DefaultTimeout
}
