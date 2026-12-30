package view

import (
	"fmt"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/client"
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

type blockingRow struct {
	node *blocking.Node
	path string // session keys from the root, joined; tells duplicates apart
}

// Blocking is the blocking tree: root blockers with the sessions stuck behind
// them. It is read-only; acting on a session means opening its detail view.
type Blocking struct {
	table      *tview.Table
	poller     watch.Feed
	status     fetchStatus
	locks      []client.Lock
	queries    []client.Query
	txns       []client.Transaction
	forest     []*blocking.Node
	rows       []blockingRow // table row i+1 shows rows[i]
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

// Selected returns the session at the selected row.
func (v *Blocking) Selected() (BlockingTarget, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row > len(v.rows) {
		return BlockingTarget{}, false
	}
	n := v.rows[row-1].node
	t := BlockingTarget{Node: n}
	for i := range v.queries {
		if v.queries[i].PID == n.PID && !n.Prepared {
			t.Query = &v.queries[i]
			break
		}
	}
	for i := range v.txns {
		if v.txns[i].PID == n.PID && !n.Prepared {
			t.Txn = &v.txns[i]
			break
		}
	}
	return t, true
}

// update folds a snapshot in. Each resource keeps its previous rows when its
// own fetch failed: a failed locks fetch marks the tree stale, a failed
// queries or transactions fetch only costs the identity it would have added.
func (v *Blocking) update(snap watch.Snapshot) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if snap.QueriesErr == nil {
		v.queries = snap.Queries
	}
	if snap.TransactionsErr == nil {
		v.txns = snap.Transactions
	}
	if snap.LocksErr != nil {
		v.status.failed(snap.LocksErr)
		return
	}
	v.locks = snap.Locks
	v.status.succeeded(snap.At)
	v.forest = blocking.BuildForest(v.locks, v.queries, v.txns)
}

func (v *Blocking) matches(n *blocking.Node) bool {
	text := strings.ToLower(v.filterText)
	for _, s := range []string{
		fmt.Sprint(n.PID), n.User, n.App, n.State, n.LockType, n.Mode, n.Relation, n.Query,
	} {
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

// flatten lists the kept nodes in display order with their tree prefixes.
func (v *Blocking) flatten() (rows []blockingRow, prefixes []string) {
	var walk func(n *blocking.Node, path, prefix, childPrefix string)
	walk = func(n *blocking.Node, path, prefix, childPrefix string) {
		path += "/" + n.Key()
		rows = append(rows, blockingRow{node: n, path: path})
		prefixes = append(prefixes, prefix)
		var kept []*blocking.Node
		for _, c := range n.Children {
			if v.keep(c) {
				kept = append(kept, c)
			}
		}
		for i, c := range kept {
			if i == len(kept)-1 {
				walk(c, path, childPrefix+"└─ ", childPrefix+"   ")
			} else {
				walk(c, path, childPrefix+"├─ ", childPrefix+"│  ")
			}
		}
	}
	for _, r := range v.forest {
		if v.keep(r) {
			walk(r, "", "", "")
		}
	}
	return rows, prefixes
}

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
	for col, h := range []string{"SESSION", "USER", "APP", "STATE", "TXN AGE", "WAIT", "DETAIL"} {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 6 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}
	v.status.placeholder(v.table)

	rows, prefixes := v.flatten()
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
		n := r.node
		color := theme.ColorFg
		attr := tcell.AttrNone
		switch {
		case n.Cycle:
			color = theme.ColorRed
		case n.Duplicate:
			color = render.ColorMuted
		case n.Link == nil && n.IdleInTransaction():
			color, attr = theme.ColorRed, tcell.AttrBold
		case n.Link == nil:
			color, attr = theme.ColorYellow, tcell.AttrBold
		}

		session := fmt.Sprint(n.PID)
		if n.Prepared {
			session = "prepared xact"
		}
		var txnAge, wait string
		if n.Link == nil && n.TxnAge > 0 {
			txnAge = render.FormatDuration(n.TxnAge)
		}
		if n.Link != nil {
			wait = render.FormatDuration(n.Wait)
		}
		state := n.State
		if state == "" {
			state = "?"
		}
		vals := []string{prefixes[i] + session, tview.Escape(n.User), tview.Escape(n.App), state, txnAge, wait, tview.Escape(blockingDetail(n))}
		for col, val := range vals {
			cell := tview.NewTableCell(val).SetTextColor(color).SetAttributes(attr)
			if col == 6 {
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
		parts = append(parts, fmt.Sprintf("blocks %d, longest wait %s", n.Blocked, render.FormatDuration(n.LongestWait)))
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
	if q := render.CollapseSpace(n.Query); q != "" && !n.Duplicate {
		parts = append(parts, render.Truncate(q, 100))
	}
	return strings.Join(parts, " · ")
}
