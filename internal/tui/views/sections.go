package views

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// sectioned lays several lists of different shapes into one table: each
// section is a title row, a column header row and its items, followed by a
// blank row. Only item rows are selectable, and each carries a key that
// identifies it across refreshes. Views that show more than one kind of thing
// (replicas and slots, running jobs and tables) use it so they still satisfy
// View with a single table.
type sectioned struct {
	t    *tview.Table
	keys []string // keys[r] is the key of table row r; "" for rows that are not items
}

func newSectioned(t *tview.Table) *sectioned { return &sectioned{t: t} }

func (s *sectioned) put(cells []*tview.TableCell, key string) {
	row := len(s.keys)
	for col, c := range cells {
		if col == 0 {
			c.SetExpansion(1)
		}
		s.t.SetCell(row, col, c)
	}
	s.keys = append(s.keys, key)
}

// title starts a section.
func (s *sectioned) title(text string) {
	s.put([]*tview.TableCell{tview.NewTableCell(escapeTags(text)).
		SetTextColor(theme.ColorLogo).SetAttributes(tcell.AttrBold).SetSelectable(false)}, "")
}

// header gives the section its column names.
func (s *sectioned) header(cols ...string) {
	cells := make([]*tview.TableCell, len(cols))
	for i, h := range cols {
		cells[i] = tview.NewTableCell(h).SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).SetSelectable(false)
	}
	s.put(cells, "")
}

// item adds a selectable row. Cell text is escaped, so database strings that
// contain brackets render verbatim.
func (s *sectioned) item(key string, color tcell.Color, cells ...string) {
	out := make([]*tview.TableCell, len(cells))
	for i, c := range cells {
		out[i] = tview.NewTableCell(escapeTags(c)).SetTextColor(color)
	}
	s.put(out, key)
}

// note adds an unselectable message row.
func (s *sectioned) note(text string, color tcell.Color) {
	s.put([]*tview.TableCell{tview.NewTableCell(escapeTags(text)).
		SetTextColor(color).SetSelectable(false)}, "")
}

// gap ends a section.
func (s *sectioned) gap() { s.note("", theme.ColorFg) }

// keyAt is the key of the item at row, or "" when row is not an item.
func keyAt(keys []string, row int) string {
	if row < 0 || row >= len(keys) {
		return ""
	}
	return keys[row]
}

// reselectKey puts the cursor back on the item a refresh or filter change
// moved: the item whose key is prevKey if it is still shown, else the item
// nearest the old row position, else the first item.
func reselectKey(t *tview.Table, prevRow int, prevKey string, keys []string) {
	if prevKey != "" {
		for r, k := range keys {
			if k == prevKey {
				t.Select(r, 0)
				return
			}
		}
	}
	best := -1
	for r, k := range keys {
		if k == "" {
			continue
		}
		if best < 0 || absInt(r-prevRow) < absInt(best-prevRow) {
			best = r
		}
	}
	if best >= 0 {
		t.Select(best, 0)
	}
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// rowMatches reports whether any of vals contains the filter, ignoring case.
func rowMatches(filter string, vals ...string) bool {
	if filter == "" {
		return true
	}
	f := strings.ToLower(filter)
	for _, v := range vals {
		if strings.Contains(strings.ToLower(v), f) {
			return true
		}
	}
	return false
}
