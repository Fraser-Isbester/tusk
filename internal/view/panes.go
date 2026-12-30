package view

import (
	"strings"
	"sync/atomic"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// A view that shows several kinds of rows (standbys and slots; running jobs
// and tables) lays them out as panes: bordered tables of their own, stacked in
// one Flex, so each has columns that fit it. The view still satisfies View:
// Table returns the pane that has the cursor, and the app puts Primitive on
// the page. Tab and Shift-Tab move between panes, as in the detail views.

// pane is one titled, bordered table, with an optional footer of notes.
type pane struct {
	root   *tview.Flex // the table above its footer, what the stack lays out
	t      *tview.Table
	footer *tview.TextView
	title  string
	keys   []string // keys[r] is the key of table row r; "" for the header and message rows
	notes  []footerNote
}

type footerNote struct {
	text  string
	color tcell.Color
}

func newPane() *pane {
	t := tview.NewTable().
		SetSelectable(true, false).
		SetSelectedStyle(theme.SelectedStyle)
	t.SetBackgroundColor(tcell.ColorDefault)
	t.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	t.SetTitleAlign(tview.AlignLeft)
	t.SetTitleColor(theme.ColorLogo)

	footer := tview.NewTextView().SetDynamicColors(true)
	footer.SetBackgroundColor(tcell.ColorDefault)

	p := &pane{t: t, footer: footer}
	p.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(t, 0, 1, true)
	p.root.SetBackgroundColor(tcell.ColorDefault)
	return p
}

// reset starts a render of the pane: it clears the table, shows the fetch
// failure (if any) on the border next to title, and writes the header. It
// returns where the cursor was, for end to restore.
func (p *pane) reset(f *fetchStatus, title string, headers ...string) (row int, key string) {
	row, _ = p.t.GetSelection()
	key = keyAt(p.keys, row)
	p.title = title
	p.t.Clear()
	p.keys = p.keys[:0]
	f.decorate(p.t)
	p.t.SetTitle(" " + title + " " + p.t.GetTitle())
	p.notes = p.notes[:0]
	if len(headers) > 0 {
		for col, h := range headers {
			cell := tview.NewTableCell(h).
				SetTextColor(theme.ColorTableHeader).
				SetAttributes(tcell.AttrBold).
				SetSelectable(false)
			if col == 0 {
				cell.SetExpansion(1)
			}
			p.t.SetCell(0, col, cell)
		}
		p.keys = append(p.keys, "")
		p.t.SetFixed(1, 0)
	} else {
		p.t.SetFixed(0, 0)
	}
	return row, key
}

// item adds a selectable row. Cell text is escaped, so strings from the
// database that contain brackets render verbatim.
func (p *pane) item(key string, color tcell.Color, cells ...string) {
	row := len(p.keys)
	for col, c := range cells {
		cell := tview.NewTableCell(render.EscapeTags(c)).SetTextColor(color)
		if col == 0 {
			cell.SetExpansion(1)
		}
		p.t.SetCell(row, col, cell)
	}
	p.keys = append(p.keys, key)
}

// message adds an unselectable row spanning the table, for a pane that has
// no items to show.
func (p *pane) message(text string, color tcell.Color) {
	p.t.SetCell(len(p.keys), 0, tview.NewTableCell(render.EscapeTags(text)).
		SetTextColor(color).SetSelectable(false).SetExpansion(1))
	p.keys = append(p.keys, "")
}

// note adds a line below the table.
func (p *pane) note(text string, color tcell.Color) {
	p.notes = append(p.notes, footerNote{text, color})
}

// end finishes a render: it puts the cursor back on the item with the key it
// was on, and sizes the footer.
func (p *pane) end(prevRow int, prevKey string) {
	p.root.Clear()
	p.root.AddItem(p.t, 0, 1, true)
	if len(p.notes) > 0 {
		var b strings.Builder
		for _, n := range p.notes {
			b.WriteString("[" + theme.Hex(n.color) + "]" + tview.Escape(n.text) + "[-]\n")
		}
		p.footer.SetText(strings.TrimSuffix(b.String(), "\n"))
		p.root.AddItem(p.footer, len(p.notes), 0, false)
	}
	reselectKey(p.t, prevRow, prevKey, p.keys)
}

// items is the number of selectable rows.
func (p *pane) items() int {
	n := 0
	for _, k := range p.keys {
		if k != "" {
			n++
		}
	}
	return n
}

// maxPaneHeight caps how tall a pane that is not the last may be; a longer
// list scrolls inside its pane, leaving the last pane room.
const maxPaneHeight = 14

// height is what the pane needs: its rows and footer inside the border.
func (p *pane) height() int { return min(len(p.keys)+len(p.notes)+2, maxPaneHeight) }

// selectedKey is the key of the row under the cursor, "" if it is not an item.
func (p *pane) selectedKey() string {
	row, _ := p.t.GetSelection()
	return keyAt(p.keys, row)
}

// text is everything the pane shows, one line per row, cells joined by " | ",
// under its title. The specs read it.
func (p *pane) text() string {
	lines := []string{p.title}
	for r := 0; r < p.t.GetRowCount(); r++ {
		var cells []string
		for c := 0; c < p.t.GetColumnCount(); c++ {
			if txt := p.t.GetCell(r, c).Text; txt != "" {
				cells = append(cells, txt)
			}
		}
		lines = append(lines, strings.Join(cells, " | "))
	}
	for _, n := range p.notes {
		lines = append(lines, n.text)
	}
	return strings.Join(lines, "\n")
}

// paneStack stacks the panes a view currently shows.
type paneStack struct {
	root  *tview.Flex
	app   atomic.Pointer[UI] // set by Start; nil in specs that never run an app
	all   []*pane
	shown []*pane
	cur   *pane
	home  *pane // the pane that has the cursor at first, if it is shown; else the first
	shows int   // how many times show has run; the first render picks the pane with the cursor
}

func newPaneStack(panes ...*pane) *paneStack {
	s := &paneStack{root: tview.NewFlex().SetDirection(tview.FlexRow), all: panes, shown: panes[:1], cur: panes[0]}
	s.root.SetBackgroundColor(tcell.ColorDefault)
	for _, p := range panes {
		p.t.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
			switch evt.Key() {
			case tcell.KeyTab:
				s.cycle(1)
				return nil
			case tcell.KeyBacktab:
				s.cycle(-1)
				return nil
			}
			return evt
		})
	}
	s.root.AddItem(panes[0].root, 0, 1, true)
	return s
}

// show lays out the given panes, top to bottom, and drops the rest. The pane
// that had the cursor keeps it if it is still shown; otherwise the first does.
func (s *paneStack) show(visible ...*pane) {
	s.shown = visible
	if s.shows == 0 {
		s.cur = visible[0]
		if s.home != nil && s.has(s.home) {
			s.cur = s.home
		}
	} else if !s.has(s.cur) {
		s.cur = visible[0]
	}
	s.shows++
	s.root.Clear()
	for i, p := range visible {
		if i == len(visible)-1 {
			s.root.AddItem(p.root, 0, 1, p == s.cur) // the last pane takes what is left
		} else {
			s.root.AddItem(p.root, p.height(), 0, p == s.cur)
		}
	}
	s.paint()
	// A pane that vanished cannot keep the keyboard.
	if ui := s.app.Load(); ui != nil {
		app := *ui
		for _, p := range s.all {
			if !s.has(p) && app.GetFocus() == p.t {
				app.SetFocus(s.cur.t)
			}
		}
	}
}

func (s *paneStack) has(p *pane) bool {
	for _, q := range s.shown {
		if q == p {
			return true
		}
	}
	return false
}

// paint marks the pane with the cursor when there is more than one. A border
// that shows a fetch failure keeps its red.
func (s *paneStack) paint() {
	for _, p := range s.shown {
		if c := p.t.GetBorderColor(); c == theme.ColorBorder || c == theme.ColorLogo {
			if len(s.shown) > 1 && p == s.cur {
				p.t.SetBorderColor(theme.ColorLogo)
			} else {
				p.t.SetBorderColor(theme.ColorBorder)
			}
		}
	}
}

// cycle moves the cursor to the next (d=1) or previous (d=-1) pane.
func (s *paneStack) cycle(d int) {
	n := len(s.shown)
	if n < 2 {
		return
	}
	for i, p := range s.shown {
		if p == s.cur {
			s.cur = s.shown[(i+d+n)%n]
			break
		}
	}
	s.paint()
	if ui := s.app.Load(); ui != nil {
		(*ui).SetFocus(s.cur.t)
	}
}

// current is the pane with the cursor.
func (s *paneStack) current() *pane { return s.cur }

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
