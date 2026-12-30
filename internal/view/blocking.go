package view

import (
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// BlockingTarget is the session selected in the blocking tree, with whatever
// the latest snapshots know about it. Query and Txn are nil when the session
// is not in that snapshot (a prepared transaction has neither).
type BlockingTarget struct {
	Node  *blocking.Node
	Query *client.Query
	Txn   *client.Transaction
}

// blockingRow is one row of the flattened forest: a session where the walk
// found it.
type blockingRow struct {
	node   *blocking.Node
	path   string            // session keys from the root, joined; tells duplicates apart
	prefix render.TreePrefix // the lines that hang it under its parent
}

// Blocking is the blocking tree: root blockers with the sessions stuck behind
// them. It is read-only; acting on a session means opening its detail view.
//
// It is not a Browser: its rows are a forest flattened under a filter of its
// own, and its cursor follows a session through the trees. So it binds the
// layers itself. A dao.Blocking builds the forest, a render.Blocking says what
// a row shows, and the view walks the trees, paints the table and keeps the
// cursor.
type Blocking struct {
	table  *tview.Table
	poller watch.Feed
	// dao turns each snapshot into a forest and knows who a node's session
	// is. It keeps state and has no lock: call it with mu held.
	dao dao.Blocking
	// renderer says what a row shows. A row needs nothing beyond its node and
	// its place in the tree, so one renderer serves every paint.
	renderer   render.Blocking
	status     fetchStatus
	forest     []*blocking.Node // the roots last built; a failed fetch keeps them
	rows       []blockingRow    // table row i+1 shows rows[i]
	filterText string
	onSelect   func(BlockingTarget)
	mu         sync.Mutex
	done       chan struct{}
}

// NewBlockingView creates the blocking tree view.
func NewBlockingView(poller watch.Feed) *Blocking {
	v := &Blocking{
		table:  tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle),
		poller: poller,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	v.table.SetSelectedFunc(func(_, _ int) {
		v.mu.Lock()
		fn := v.onSelect
		v.mu.Unlock()
		if t, ok := v.Selected(); ok && fn != nil {
			fn(t)
		}
	})
	return v
}

// SetOnSelect sets the callback run when Enter is pressed on a session.
func (v *Blocking) SetOnSelect(fn func(BlockingTarget)) {
	v.mu.Lock()
	v.onSelect = fn
	v.mu.Unlock()
}

// Table returns the underlying tview.Table.
func (v *Blocking) Table() *tview.Table { return v.table }

// ItemCount is the number of root blockers.
func (v *Blocking) ItemCount() int { v.mu.Lock(); defer v.mu.Unlock(); return len(v.forest) }

// Start subscribes to the shared snapshot stream.
func (v *Blocking) Start(app UI) {
	v.Stop() // a second Start must not orphan the first subscription
	snaps, unsubscribe := v.poller.Subscribe()
	done := make(chan struct{})
	v.done = done
	go func() {
		defer unsubscribe()
		for {
			select {
			case snap, ok := <-snaps:
				if !ok {
					return
				}
				v.update(snap)
				app.QueueUpdateDraw(func() { v.render() })
			case <-done:
				return
			}
		}
	}()
}

// Stop unsubscribes from the snapshot stream.
func (v *Blocking) Stop() {
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// Load folds snap in as a delivered snapshot would and redraws. It lets a
// caller that already holds a snapshot (and the specs) fill the view without a
// feed; call it on the UI goroutine.
func (v *Blocking) Load(snap watch.Snapshot) {
	v.update(snap)
	v.render()
}

// SetFilter keeps the sessions that match text, and their ancestors.
func (v *Blocking) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// Selected returns the session at the selected row. The node is the one
// drawn; its query and transaction come from the latest snapshots, which can
// be newer than the paint.
func (v *Blocking) Selected() (BlockingTarget, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row > len(v.rows) {
		return BlockingTarget{}, false
	}
	n := v.rows[row-1].node
	return BlockingTarget{Node: n, Query: v.dao.Query(n), Txn: v.dao.Transaction(n)}, true
}

// update folds a snapshot in. A snapshot the dao can build no forest from
// keeps the trees there were and marks them stale.
func (v *Blocking) update(snap watch.Snapshot) {
	v.mu.Lock()
	defer v.mu.Unlock()
	forest, err := v.dao.Forest(snap)
	if err != nil {
		v.status.failed(err)
		return
	}
	v.forest = forest
	v.status.succeeded(snap.At)
}

// matches reports whether n itself passes the filter. The filter is the text
// as typed, looked for in any case and anywhere in what the renderer offers
// for a session; it has none of the syntax the list views' filters have.
func (v *Blocking) matches(n *blocking.Node) bool {
	text := strings.ToLower(v.filterText)
	for _, s := range v.renderer.Match(n) {
		if strings.Contains(strings.ToLower(s), text) {
			return true
		}
	}
	return false
}

// keep reports whether n or any descendant matches the filter.
func (v *Blocking) keep(n *blocking.Node) bool {
	if v.filterText == "" || v.matches(n) {
		return true
	}
	for _, c := range n.Children {
		if v.keep(c) {
			return true
		}
	}
	return false
}

// flatten lists the kept nodes in display order, each with its place in its
// tree.
func (v *Blocking) flatten() []blockingRow {
	var rows []blockingRow
	var walk func(n *blocking.Node, path string, prefix render.TreePrefix)
	walk = func(n *blocking.Node, path string, prefix render.TreePrefix) {
		path += "/" + n.Key()
		rows = append(rows, blockingRow{node: n, path: path, prefix: prefix})
		var kept []*blocking.Node
		for _, c := range n.Children {
			if v.keep(c) {
				kept = append(kept, c)
			}
		}
		for i, c := range kept {
			walk(c, path, prefix.Child(i == len(kept)-1))
		}
	}
	for _, r := range v.forest {
		if v.keep(r) {
			walk(r, "", render.TreePrefix{})
		}
	}
	return rows
}

// render repaints the table from the forest. It runs on the UI goroutine.
func (v *Blocking) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	// Remember the selection by session, not by row: a refresh can re-root
	// the tree and move every row.
	prevRow, _ := v.table.GetSelection()
	var prevPath, prevKey string
	if prevRow >= 1 && prevRow <= len(v.rows) {
		prevPath, prevKey = v.rows[prevRow-1].path, v.rows[prevRow-1].node.Key()
	}

	v.table.Clear()
	v.status.decorate(v.table)
	header := v.renderer.Header()
	for col, h := range header {
		cell := tview.NewTableCell(h.Name).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if h.Expand {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}
	v.status.placeholder(v.table)

	rows := v.flatten()
	v.rows = rows
	if len(rows) == 0 {
		switch {
		case v.status.err != nil && !v.status.loaded():
			// placeholder already says why
		case v.filterText != "" && len(v.forest) > 0:
			noteRow(v.table, "No blocking sessions match the filter")
		default:
			noteRow(v.table, "No blocking")
		}
		return
	}

	for i, r := range rows {
		for col, c := range v.renderer.Cells(r.node, r.prefix) {
			cell := tview.NewTableCell(c.Text).SetTextColor(c.Color).SetAttributes(c.Attrs)
			if col < len(header) && header[col].Expand {
				cell.SetExpansion(1)
			}
			v.table.SetCell(i+1, col, cell)
		}
	}

	// Exact occurrence first (duplicates look alike), then the session wherever
	// it went, then the old row position.
	for i, r := range rows {
		if prevPath != "" && r.path == prevPath {
			v.table.Select(i+1, 0)
			return
		}
	}
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.node.Key()
	}
	ui.Reselect(v.table, prevRow, prevKey, keys)
	if row, _ := v.table.GetSelection(); row >= v.table.GetRowCount() {
		v.table.Select(v.table.GetRowCount()-1, 0)
	}
}
