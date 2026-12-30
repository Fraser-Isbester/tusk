package render

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Blocking renders the blocking forest: one row for each place a session
// occurs in it.
//
// It is not a Renderer, because a row is not a resource on its own. What a
// row shows depends on where the walk of the forest found the session (its
// TreePrefix), and the filter is asked about sessions, drawn or not, before
// there are rows (Match).
type Blocking struct{}

// Header returns the columns.
func (Blocking) Header() model1.Header {
	return model1.Columns("SESSION", "USER", "APP", "STATE", "TXN AGE", "WAIT", "*DETAIL")
}

// Cells returns the cells of one row: one occurrence of a session, drawn
// behind prefix.
//
// A row has one look for all its cells, the first of these that applies: red
// for a session on a cycle, muted for a repeat of a session shown above, and
// bold for a root, which is where a pile-up starts. A root that sits idle in
// its transaction is the usual culprit and red; any other root is a warning
// and yellow.
func (Blocking) Cells(n *blocking.Node, prefix TreePrefix) []model1.Cell {
	color, attrs := theme.ColorFg, tcell.AttrNone
	switch {
	case n.Cycle:
		color = theme.ColorRed
	case n.Duplicate:
		color = ColorMuted
	case n.Link == nil && n.IdleInTransaction():
		color, attrs = theme.ColorRed, tcell.AttrBold
	case n.Link == nil:
		color, attrs = theme.ColorYellow, tcell.AttrBold
	}

	session := fmt.Sprint(n.PID)
	if n.Prepared {
		session = "prepared xact"
	}
	var txnAge, wait string
	if n.Link == nil && n.TxnAge > 0 {
		txnAge = FormatDuration(n.TxnAge)
	}
	if n.Link != nil {
		wait = FormatDuration(n.Wait)
	}
	state := n.State
	if state == "" {
		state = "?"
	}

	// Escaped the way tview.Escape does it, not with EscapeTags: the two leave
	// different text in a cell, and a copied row is read back from that text.
	texts := []string{
		prefix.String() + session,
		tview.Escape(n.User),
		tview.Escape(n.App),
		state,
		txnAge,
		wait,
		tview.Escape(blockingDetail(n)),
	}
	cells := make([]model1.Cell, len(texts))
	for i, text := range texts {
		cells[i] = model1.Cell{Text: text, Color: color, Attrs: attrs}
	}
	return cells
}

// Match returns what a filter is tested against for n: the session's own
// fields and its whole statement, not the cells. Text that only exists on
// screen ("prepared xact", an age, "blocks 2") is not among them.
func (Blocking) Match(n *blocking.Node) []string {
	return []string{fmt.Sprint(n.PID), n.User, n.App, n.State, n.LockType, n.Mode, n.Relation, n.Query}
}

// blockingDetail is the last column: for a root, what it is holding up; for a
// waiter, what it waits for; then the statement.
func blockingDetail(n *blocking.Node) string {
	var parts []string
	switch {
	case n.Cycle && n.Duplicate:
		parts = append(parts, "cycle: waits on a session above")
	case n.Cycle:
		parts = append(parts, "CYCLE (deadlock?)")
	case n.Duplicate:
		parts = append(parts, "also blocked by another session, shown above")
	}
	if n.Link == nil {
		parts = append(parts, fmt.Sprintf("blocks %d, longest wait %s", n.Blocked, FormatDuration(n.LongestWait)))
		if n.Prepared {
			parts = append(parts, "PREPARED TRANSACTION (see pg_prepared_xacts)")
		} else if n.IdleInTransaction() {
			parts = append(parts, "IDLE IN TXN")
		}
	} else {
		w := "waits " + n.LockType
		if n.Mode != "" {
			w += " " + n.Mode
		}
		if n.Relation != "" {
			w += " on " + n.Relation
		}
		parts = append(parts, w)
		if n.Blocked > 0 {
			parts = append(parts, fmt.Sprintf("blocks %d", n.Blocked))
		}
	}
	if q := CollapseSpace(n.Query); q != "" && !n.Duplicate {
		parts = append(parts, Truncate(q, 100))
	}
	return strings.Join(parts, " · ")
}

// TreePrefix is the guide lines ahead of a row of a tree, the ones that show
// whose child the row is. The zero value is a root's: no lines.
type TreePrefix struct {
	// row goes ahead of the row itself, below ahead of the lines of every row
	// under it.
	row, below string
}

// Child returns the prefix of a child of the row p belongs to. last says the
// child is the last one drawn, so that no line runs on beneath it.
func (p TreePrefix) Child(last bool) TreePrefix {
	if last {
		return TreePrefix{row: p.below + "└─ ", below: p.below + "   "}
	}
	return TreePrefix{row: p.below + "├─ ", below: p.below + "│  "}
}

// String returns the lines as they are drawn.
func (p TreePrefix) String() string { return p.row }
