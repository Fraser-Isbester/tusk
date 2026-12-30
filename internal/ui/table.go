// Package ui holds the widgets: what they draw and how the cursor moves in
// them. A widget is handed model1 data and knows nothing about Postgres.
package ui

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// Restore says where the cursor goes after a repaint.
type Restore int

const (
	// RestoreIndex keeps the cursor on the same row number while that row
	// still exists.
	RestoreIndex Restore = iota
	// RestoreIndexOrFirst is RestoreIndex, and a cursor that is nowhere goes
	// to the first row, so keys that act on the selected row work on entry.
	RestoreIndexOrFirst
	// RestoreKey follows the row the cursor was on by its identity, and when
	// that row is gone keeps the row number while it still exists.
	RestoreKey
	// RestoreKeyOrClamp follows the row by its identity, and when that row is
	// gone keeps the row number, clamped to the last row. It is for tables
	// with keys that signal the selected session: the cursor is never left on
	// nothing while there are rows.
	RestoreKeyOrClamp
)

// Table paints model1.TableData into a tview.Table and puts the cursor back
// where the user had it.
//
// The embedded tview.Table is the primitive that goes on a page and takes
// focus; Table only decides what is in it.
type Table struct {
	*tview.Table
	restore Restore
	ids     []any // identity of each row painted last, top to bottom
}

// NewTable returns an empty, bordered table with selectable rows and a fixed
// header row.
func NewTable(restore Restore) *Table {
	t := tview.NewTable().
		SetSelectable(true, false).
		SetFixed(1, 0).
		SetSelectedStyle(theme.SelectedStyle)
	t.SetBackgroundColor(tcell.ColorDefault)
	t.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return &Table{Table: t, restore: restore}
}

// Update repaints the table from data. Call it on the UI goroutine.
func (t *Table) Update(data *model1.TableData) {
	sel, _ := t.GetSelection()
	var prev any
	if sel >= 1 && sel-1 < len(t.ids) {
		prev = t.ids[sel-1]
	}
	// A row with no identity can only be found again by its number.
	have := prev != nil && prev != ""

	t.Clear()
	Decorate(t.Table, data.Status)

	for col, h := range data.Header {
		name := h.Name
		if data.Sort.Name != "" && name == data.Sort.Name {
			if data.Sort.Asc {
				name += " ▲"
			} else {
				name += " ▼"
			}
		}
		cell := tview.NewTableCell(name).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if h.Expand {
			cell.SetExpansion(1)
		}
		t.SetCell(0, col, cell)
	}

	notes := data.Notes
	if len(notes) == 0 {
		if n, ok := Placeholder(data.Status); ok {
			notes = []model1.Note{n}
		}
	}
	for i, n := range notes {
		cell := tview.NewTableCell(n.Text).SetTextColor(n.Color).SetSelectable(false)
		if n.Expand {
			cell.SetExpansion(1)
		}
		t.SetCell(1+i, 0, cell)
	}

	// Rows go over any note: rows that are there are worth more than the
	// reason there might have been none.
	t.ids = t.ids[:0]
	for i, row := range data.Rows {
		for col, c := range row.Cells {
			cell := tview.NewTableCell(c.Text).SetTextColor(c.Color)
			if c.Attrs != 0 {
				cell.SetAttributes(c.Attrs)
			}
			if col < len(data.Header) && data.Header[col].Expand {
				cell.SetExpansion(1)
			}
			t.SetCell(1+i, col, cell)
		}
		t.ids = append(t.ids, row.ID)
	}
	if len(data.Rows) == 0 && len(data.Notes) > 0 {
		// The view put its own explanation where the rows would be. There is
		// nothing to put the cursor on, so it stays where it is.
		return
	}

	switch t.restore {
	case RestoreKeyOrClamp:
		if r := RestoreRow(sel, have, prev, len(t.ids), func(i int) any { return t.ids[i] }); r > 0 {
			t.Select(r, 0)
		}
	case RestoreKey:
		Reselect(t.Table, sel, prev, t.ids)
	case RestoreIndexOrFirst:
		switch {
		case sel > 0 && sel < t.GetRowCount():
			t.Select(sel, 0)
		case len(data.Rows) > 0:
			t.Select(1, 0)
		}
	default:
		if sel > 0 && sel < t.GetRowCount() {
			t.Select(sel, 0)
		}
	}
}

// RestoreRow returns the table row to select after a redraw of n data rows: the
// row now holding the identity that was selected before (want, when have),
// and only when that is gone the old row index clamped to the table. Selecting
// by index would leave the cursor on whatever row slid into that place, which
// is how a key pressed a moment later could signal a different session than
// the one the user was looking at. 0 means select nothing.
func RestoreRow[K comparable](old int, have bool, want K, n int, key func(i int) K) int {
	if have {
		for i := 0; i < n; i++ {
			if key(i) == want {
				return i + 1
			}
		}
	}
	if n == 0 || old < 1 {
		return 0
	}
	return min(old, n)
}

// Reselect puts the cursor back on the row a refresh or filter change moved:
// the row whose key equals prevKey if it is still shown, else the old row
// position if that still exists. keys[i] is the key of table row i+1. A nil
// or empty prevKey is no key.
func Reselect[K comparable](t *tview.Table, prevRow int, prevKey K, keys []K) {
	var none K
	if prevKey != none && any(prevKey) != any("") {
		for i, k := range keys {
			if k == prevKey {
				t.Select(i+1, 0)
				return
			}
		}
	}
	if prevRow > 0 && prevRow < t.GetRowCount() {
		t.Select(prevRow, 0)
	}
}
