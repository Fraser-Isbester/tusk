package view

import (
	"cmp"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
)

func TestParseFilter_Substring(t *testing.T) {
	f := model1.ParseFilter("select")
	if f.Empty() || f.IsRegex || f.Inverse || f.Invalid() {
		t.Fatalf("unexpected filter flags: %+v", f)
	}
	if !f.Match("alice", "SELECT * FROM users") {
		t.Fatal("expected case-insensitive substring match")
	}
	if f.Match("alice", "UPDATE users SET a = 1") {
		t.Fatal("expected non-matching row to return false")
	}
}

func TestParseFilter_Empty(t *testing.T) {
	for _, raw := range []string{"", "   ", "!", "-f", "/", "!/"} {
		f := model1.ParseFilter(raw)
		if !f.Empty() {
			t.Errorf("model1.ParseFilter(%q): expected Empty()=true, got %+v", raw, f)
		}
		if !f.Match("anything") {
			t.Errorf("model1.ParseFilter(%q): empty filter should match everything", raw)
		}
	}
}

func TestParseFilter_Regex(t *testing.T) {
	f := model1.ParseFilter(`/^(alice|bob)$`)
	if !f.IsRegex || f.Invalid() || f.Inverse {
		t.Fatalf("unexpected filter flags: %+v", f)
	}
	if !f.Match("Alice", "SELECT 1") {
		t.Fatal("expected case-insensitive regex match")
	}
	if f.Match("charlie", "SELECT 1") {
		t.Fatal("expected non-match for charlie")
	}

	// Explicit case-sensitive override inside regex.
	cs := model1.ParseFilter(`/(?-i)^Alice$`)
	if cs.Invalid() {
		t.Fatalf("unexpected regex error: %v", cs.Err)
	}
	if !cs.Match("Alice") || cs.Match("alice") {
		t.Fatal("expected (?-i) to enforce case sensitivity")
	}
}

func TestParseFilter_InvalidRegex(t *testing.T) {
	f := model1.ParseFilter(`/[unclosed`)
	if !f.IsRegex {
		t.Fatal("expected IsRegex=true")
	}
	if !f.Invalid() || f.Err == nil {
		t.Fatal("expected Invalid()=true and non-nil Err for invalid regex")
	}
	// Must not panic and should fall back to case-insensitive substring match.
	if !f.Match("foo [unclosed bar") {
		t.Fatal("expected fallback substring match on invalid regex")
	}
	if f.Match("foo bar") {
		t.Fatal("expected non-match on fallback substring")
	}
}

func TestParseFilter_Inverse(t *testing.T) {
	cases := []struct {
		raw   string
		field string
		want  bool
	}{
		{"!idle", "active", true},
		{"!idle", "idle in transaction", false},
		{"-f idle", "active", true},
		{"-f idle", "IDLE", false},
		{"!/^pg_", "app_user", true},
		{"!/^pg_", "pg_monitor", false},
		{"-f /^pg_", "app_user", true},
		{"-f /^pg_", "pg_stat", false},
	}
	for _, tc := range cases {
		f := model1.ParseFilter(tc.raw)
		if !f.Inverse {
			t.Errorf("model1.ParseFilter(%q): expected Inverse=true", tc.raw)
		}
		if got := f.Match(tc.field); got != tc.want {
			t.Errorf("model1.ParseFilter(%q).Match(%q) = %v, want %v", tc.raw, tc.field, got, tc.want)
		}
	}
}

type sampleRow struct {
	pid      int
	user     string
	duration time.Duration
	started  time.Time
}

func newSampleTableView() *TableView[sampleRow] {
	return NewTableView(TableSpec[sampleRow]{
		Columns: []TableColumn[sampleRow]{
			{
				Header:  "PID",
				Align:   tview.AlignRight,
				SortKey: 'P',
				Compare: func(a, b sampleRow) int { return cmp.Compare(a.pid, b.pid) },
				Text:    func(r sampleRow) string { return fmt.Sprintf("%d", r.pid) },
			},
			{
				Header:  "USER",
				SortKey: 'U',
				Compare: func(a, b sampleRow) int { return strings.Compare(a.user, b.user) },
				Text:    func(r sampleRow) string { return r.user },
			},
			{
				Header:  "DURATION",
				Align:   tview.AlignRight,
				SortKey: 'D',
				Compare: func(a, b sampleRow) int { return cmp.Compare(a.duration, b.duration) },
				Text:    func(r sampleRow) string { return render.FormatDuration(r.duration) },
			},
		},
		Key: func(r sampleRow) string {
			return fmt.Sprintf("%d:%d", r.pid, r.started.UnixNano())
		},
		FilterFields: func(r sampleRow) []string {
			return []string{fmt.Sprintf("%d", r.pid), r.user}
		},
		Target: func(r sampleRow) (client.Target, bool) {
			if r.pid <= 0 {
				return client.Target{}, false
			}
			return client.Target{
				Backend: client.BackendID{PID: r.pid, BackendStart: r.started},
			}, true
		},
	})
}

func TestTableView_FilterAndSort(t *testing.T) {
	tv := newSampleTableView()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tv.SetItems([]sampleRow{
		{pid: 102, user: "bob", duration: 5 * time.Second, started: t0},
		{pid: 101, user: "alice", duration: 20 * time.Second, started: t0},
		{pid: 103, user: "charlie", duration: 1 * time.Second, started: t0},
	})

	if tv.ItemCount() != 3 {
		t.Fatalf("ItemCount() = %d, want 3", tv.ItemCount())
	}

	// Shift+D sorts by DURATION descending first, then ascending on second press.
	capture := tv.Table().GetInputCapture()
	if ev := capture(tcell.NewEventKey(tcell.KeyRune, 'D', tcell.ModShift)); ev != nil {
		t.Fatal("expected Shift+D to be consumed")
	}
	col, asc := tv.SortState()
	if col != "DURATION" || asc {
		t.Fatalf("SortState() = (%q, %v), want (DURATION, false)", col, asc)
	}
	vis := tv.VisibleItems()
	if vis[0].pid != 101 || vis[1].pid != 102 || vis[2].pid != 103 {
		t.Fatalf("unexpected descending duration order: %+v", vis)
	}
	if !strings.Contains(tv.Table().GetCell(0, 2).Text, "▼") {
		t.Fatalf("expected descending arrow in header, got %q", tv.Table().GetCell(0, 2).Text)
	}

	// Second Shift+D flips to ascending.
	capture(tcell.NewEventKey(tcell.KeyRune, 'D', tcell.ModShift))
	vis = tv.VisibleItems()
	if vis[0].pid != 103 || vis[1].pid != 102 || vis[2].pid != 101 {
		t.Fatalf("unexpected ascending duration order: %+v", vis)
	}
	if !strings.Contains(tv.Table().GetCell(0, 2).Text, "▲") {
		t.Fatalf("expected ascending arrow in header, got %q", tv.Table().GetCell(0, 2).Text)
	}

	// Inverse filter removes bob.
	tv.SetFilter("!bob")
	if tv.ItemCount() != 2 {
		t.Fatalf("ItemCount() after !bob = %d, want 2", tv.ItemCount())
	}
	for _, r := range tv.VisibleItems() {
		if r.user == "bob" {
			t.Fatal("bob should have been filtered out")
		}
	}
}

func TestTableView_SelectionRestorationByIdentity(t *testing.T) {
	tv := newSampleTableView()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r1 := sampleRow{pid: 101, user: "alice", started: t0}
	r2 := sampleRow{pid: 102, user: "bob", started: t0}
	r3 := sampleRow{pid: 103, user: "charlie", started: t0}

	tv.SetItems([]sampleRow{r1, r2, r3})
	// Select bob (row 2).
	tv.Table().Select(2, 0)
	sel, ok := tv.SelectedItem()
	if !ok || sel.pid != 102 {
		t.Fatalf("expected bob selected, got %+v (ok=%v)", sel, ok)
	}

	// Reorder so bob moves to index 2 (table row 3).
	tv.SetItems([]sampleRow{r3, r1, r2})
	sel, ok = tv.SelectedItem()
	if !ok || sel.pid != 102 {
		t.Fatalf("expected bob to remain selected after reorder, got %+v (ok=%v)", sel, ok)
	}

	// Remove bob; selection should clamp to a valid row.
	tv.SetItems([]sampleRow{r3, r1})
	sel, ok = tv.SelectedItem()
	if !ok || sel.pid != 101 {
		t.Fatalf("expected selection to clamp to last row (101), got %+v (ok=%v)", sel, ok)
	}
}

func TestTableView_MultiSelectAndTargets(t *testing.T) {
	tv := newSampleTableView()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tv.SetItems([]sampleRow{
		{pid: 101, user: "alice", started: t0},
		{pid: 102, user: "bob", started: t0},
		{pid: 103, user: "charlie", started: t0},
	})

	// Without marks, SelectedItems returns the single cursor row.
	tv.Table().Select(1, 0)
	got := tv.SelectedItems()
	if len(got) != 1 || got[0].pid != 101 {
		t.Fatalf("unmarked SelectedItems() = %+v, want [101]", got)
	}

	capture := tv.Table().GetInputCapture()

	// Space marks row 1 (101) and advances cursor to row 2 (102).
	if ev := capture(tcell.NewEventKey(tcell.KeyRune, ' ', 0)); ev != nil {
		t.Fatal("expected Space to be consumed")
	}
	if tv.MarkedCount() != 1 {
		t.Fatalf("MarkedCount() = %d, want 1", tv.MarkedCount())
	}
	cur, ok := tv.SelectedItem()
	if !ok || cur.pid != 102 {
		t.Fatalf("expected cursor to advance to 102, got %+v", cur)
	}

	// Space marks row 2 (102) and advances cursor to row 3 (103).
	capture(tcell.NewEventKey(tcell.KeyRune, ' ', 0))
	got = tv.SelectedItems()
	if len(got) != 2 || got[0].pid != 101 || got[1].pid != 102 {
		t.Fatalf("marked SelectedItems() = %+v, want [101, 102]", got)
	}

	// SelectedTargets extracts client.Target for all marked items.
	targets := tv.SelectedTargets()
	if len(targets) != 2 || targets[0].Backend.PID != 101 || targets[1].Backend.PID != 102 {
		t.Fatalf("SelectedTargets() = %+v, want PIDs [101, 102]", targets)
	}

	// Esc clears marks and consumes the event when marks are present.
	if ev := capture(tcell.NewEventKey(tcell.KeyEsc, 0, 0)); ev != nil {
		t.Fatal("expected Esc to be consumed when clearing marks")
	}
	if tv.MarkedCount() != 0 {
		t.Fatalf("MarkedCount() after Esc = %d, want 0", tv.MarkedCount())
	}

	// Esc passes through when no marks are active.
	if ev := capture(tcell.NewEventKey(tcell.KeyEsc, 0, 0)); ev == nil {
		t.Fatal("expected Esc to pass through when no marks exist")
	}

	// Space + Ctrl-A clears marks.
	capture(tcell.NewEventKey(tcell.KeyRune, ' ', 0))
	if tv.MarkedCount() != 1 {
		t.Fatalf("MarkedCount() = %d, want 1", tv.MarkedCount())
	}
	if ev := capture(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0)); ev != nil {
		t.Fatal("expected Ctrl-A to be consumed")
	}
	if tv.MarkedCount() != 0 {
		t.Fatalf("MarkedCount() after Ctrl-A = %d, want 0", tv.MarkedCount())
	}
}
