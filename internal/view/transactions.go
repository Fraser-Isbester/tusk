package view

import (
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Transactions is the transaction monitor view.
type Transactions struct {
	table        *tview.Table
	db           client.Source
	data         []client.Transaction
	completed    []client.Transaction
	visibleData  []client.Transaction
	engine       *rules.Engine
	filterText   string
	queryHistory *client.QueryHistory
	prevPIDs     map[int]client.Transaction
	sortCol      string
	sortAsc      bool
	poller       watch.Feed
	notify       func(string) // shows a one-line message; called on the UI goroutine
	killer       *Killer
	app          UI
	status       fetchStatus
	mu           sync.Mutex
	done         chan struct{}
}

// SetNotify sets where one-line messages (such as the read-only refusal) go.
func (v *Transactions) SetNotify(f func(string)) { v.notify = f }

// SetKiller sets what handles t. Without one it does nothing.
func (v *Transactions) SetKiller(k *Killer) { v.killer = k }

// SetQueryHistory sets the shared query history, read to show per-transaction
// query counts. Recording happens once per snapshot in the App, not here.
func (v *Transactions) SetQueryHistory(h *client.QueryHistory) {
	v.queryHistory = h
}

// SetEngine sets the rules engine for violation indicators.
func (v *Transactions) SetEngine(e *rules.Engine) {
	v.engine = e
}

// NewTransactionsView creates a new Transactions view.
func NewTransactionsView(database client.Source, poller watch.Feed) *Transactions {
	v := &Transactions{
		table:   tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle),
		db:      database,
		poller:  poller,
		sortCol: "TXN AGE",
		sortAsc: false, // longest first
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Modifiers()&tcell.ModShift != 0 && event.Key() == tcell.KeyRune {
			col := ""
			switch event.Rune() {
			case 'P':
				col = "PID"
			case 'U':
				col = "USER"
			case 'A':
				col = "APP"
			case 'S':
				col = "STATE"
			case 'T':
				col = "TXN AGE"
			case 'Q':
				col = "Q AGE"
			case 'L':
				col = "LOCKS"
			}
			if col != "" {
				v.toggleSort(col)
				return nil
			}
		}
		if event.Rune() == 't' {
			v.terminateSelected()
			return nil
		}
		return event
	})
	return v
}

// Table returns the underlying tview.Table.
func (v *Transactions) Table() *tview.Table { return v.table }

// ItemCount returns the number of transactions.
func (v *Transactions) ItemCount() int { v.mu.Lock(); defer v.mu.Unlock(); return len(v.data) }

// Start subscribes to the shared snapshot stream.
func (v *Transactions) Start(app UI) {
	v.Stop() // a second Start must not orphan the first subscription
	snaps, unsubscribe := v.poller.Subscribe()
	done := make(chan struct{})
	v.done = done
	v.app = app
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
func (v *Transactions) Stop() {
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

func (v *Transactions) toggleSort(col string) {
	v.mu.Lock()
	if v.sortCol == col {
		v.sortAsc = !v.sortAsc
	} else {
		v.sortCol = col
		v.sortAsc = true
	}
	v.mu.Unlock()
	v.render()
}

func (v *Transactions) sortData(data []client.Transaction) {
	if v.sortCol == "" {
		return
	}
	sort.SliceStable(data, func(i, j int) bool {
		var less bool
		switch v.sortCol {
		case "PID":
			less = data[i].PID < data[j].PID
		case "USER":
			less = data[i].User < data[j].User
		case "APP":
			less = data[i].App < data[j].App
		case "STATE":
			less = data[i].State < data[j].State
		case "TXN AGE":
			less = data[i].XactDuration < data[j].XactDuration
		case "Q AGE":
			less = data[i].QueryDuration < data[j].QueryDuration
		case "LOCKS":
			less = data[i].LockCount < data[j].LockCount
		default:
			return false
		}
		if !v.sortAsc {
			return !less
		}
		return less
	})
}

// SetFilter sets the filter text for searching across all columns.
func (v *Transactions) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// update folds a snapshot into the view's state. A failed fetch keeps the
// previous data (and completed-tracking state) rather than showing it empty.
func (v *Transactions) update(snap watch.Snapshot) {
	if snap.TransactionsErr != nil {
		v.mu.Lock()
		v.status.failed(snap.TransactionsErr)
		v.mu.Unlock()
		return
	}
	// The view sorts its slice in place on render; copy so the snapshot shared
	// with other consumers is never mutated.
	data := slices.Clone(snap.Transactions)

	currentPIDs := make(map[int]bool)
	for _, t := range data {
		currentPIDs[t.PID] = true
	}

	v.mu.Lock()
	if v.prevPIDs != nil {
		for pid, prev := range v.prevPIDs {
			if !currentPIDs[pid] && prev.User != "(system)" {
				prev.State = "completed"
				v.completed = append(v.completed, prev)
			}
		}
	}
	if len(v.completed) > 20 {
		v.completed = v.completed[len(v.completed)-20:]
	}

	v.prevPIDs = make(map[int]client.Transaction)
	for _, t := range data {
		v.prevPIDs[t.PID] = t
	}
	v.data = data
	v.status.succeeded(snap.At)
	v.mu.Unlock()
}

func (v *Transactions) render() {
	v.mu.Lock()
	defer v.mu.Unlock()
	sel, _ := v.table.GetSelection()
	var want client.TargetKey
	haveWant := sel >= 1 && sel-1 < len(v.visibleData)
	if haveWant {
		want = txnKey(v.visibleData[sel-1])
	}
	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"PID", "USER", "APP", "STATE", "TXN AGE", "Q AGE", "QUERIES", "LOCKS", "VIOLATIONS"}
	for i, h := range headers {
		if h == v.sortCol {
			arrow := "▲"
			if !v.sortAsc {
				arrow = "▼"
			}
			headers[i] = h + " " + arrow
		}
	}
	v.sortData(v.data)

	var violatedPIDs map[int]rules.Violation
	if v.engine != nil {
		violatedPIDs = v.engine.ViolatedPIDs()
	}

	for col, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 2 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}

	v.visibleData = v.visibleData[:0]
	v.status.placeholder(v.table)

	row := 1
	for _, txn := range v.data {
		if txn.User == "(system)" {
			continue
		}
		pid := fmt.Sprintf("%d", txn.PID)
		txnAge := render.FormatDuration(txn.XactDuration)
		qAge := render.FormatDuration(txn.QueryDuration)

		filter := model1.ParseFilter(v.filterText)
		if !filter.Match(pid, txn.User, txn.App, txn.State, txnAge, qAge) {
			continue
		}

		v.visibleData = append(v.visibleData, txn)

		color := theme.ColorFg
		v.table.SetCell(row, 0, tview.NewTableCell(pid).SetTextColor(color))
		v.table.SetCell(row, 1, tview.NewTableCell(txn.User).SetTextColor(color))
		v.table.SetCell(row, 2, tview.NewTableCell(txn.App).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 3, tview.NewTableCell(txn.State).SetTextColor(color))
		v.table.SetCell(row, 4, tview.NewTableCell(txnAge).SetTextColor(color))
		v.table.SetCell(row, 5, tview.NewTableCell(qAge).SetTextColor(color))

		queryCount := 1
		if v.queryHistory != nil {
			if entries := v.queryHistory.Get(txn.PID, txn.XactStart); len(entries) > 0 {
				queryCount = len(entries)
			}
		}
		v.table.SetCell(row, 6, tview.NewTableCell(fmt.Sprintf("%d", queryCount)).SetTextColor(color))
		v.table.SetCell(row, 7, tview.NewTableCell(fmt.Sprintf("%d", txn.LockCount)).SetTextColor(color))

		// Violations column
		violStr := ""
		violCol := theme.ColorFg
		if violatedPIDs != nil {
			if viol, ok := violatedPIDs[txn.PID]; ok {
				violStr = viol.RuleName + " " + render.ViolationIcon(viol)
				violCol = render.ViolationColor(violatedPIDs, txn.PID)
			}
		}
		v.table.SetCell(row, 8, tview.NewTableCell(violStr).SetTextColor(violCol))
		row++
	}

	// Completed transactions in grey
	completedFilter := model1.ParseFilter(v.filterText)
	for _, txn := range v.completed {
		if txn.User == "(system)" {
			continue
		}
		pid := fmt.Sprintf("%d", txn.PID)
		txnAge := render.FormatDuration(txn.XactDuration)
		qAge := render.FormatDuration(txn.QueryDuration)

		if !completedFilter.Match(pid, txn.User, txn.App, "completed", txnAge, qAge) {
			continue
		}

		v.visibleData = append(v.visibleData, txn)
		grey := theme.ColorDim

		queryCount := 1
		if v.queryHistory != nil {
			if entries := v.queryHistory.Get(txn.PID, txn.XactStart); len(entries) > 0 {
				queryCount = len(entries)
			}
		}

		v.table.SetCell(row, 0, tview.NewTableCell(pid).SetTextColor(grey))
		v.table.SetCell(row, 1, tview.NewTableCell(txn.User).SetTextColor(grey))
		v.table.SetCell(row, 2, tview.NewTableCell(txn.App).SetTextColor(grey).SetExpansion(1))
		v.table.SetCell(row, 3, tview.NewTableCell("completed").SetTextColor(grey))
		v.table.SetCell(row, 4, tview.NewTableCell(txnAge).SetTextColor(grey))
		v.table.SetCell(row, 5, tview.NewTableCell(qAge).SetTextColor(grey))
		v.table.SetCell(row, 6, tview.NewTableCell(fmt.Sprintf("%d", queryCount)).SetTextColor(grey))
		v.table.SetCell(row, 7, tview.NewTableCell(fmt.Sprintf("%d", txn.LockCount)).SetTextColor(grey))
		v.table.SetCell(row, 8, tview.NewTableCell("").SetTextColor(grey))
		row++
	}

	if r := ui.RestoreRow(sel, haveWant, want, len(v.visibleData), func(i int) client.TargetKey { return txnKey(v.visibleData[i]) }); r > 0 {
		v.table.Select(r, 0)
	}
}

// txnKey is the identity of a row: the session and its transaction.
func txnKey(t client.Transaction) client.TargetKey {
	return client.TransactionTarget(t.ID(), t.XactStart).Key()
}

// SelectedTransaction returns the transaction at the currently selected row.
func (v *Transactions) SelectedTransaction() (client.Transaction, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.visibleData) {
		return client.Transaction{}, false
	}
	return v.visibleData[idx], true
}

// terminateSelected terminates the session of the transaction selected right
// now, pinned to that transaction. It runs on the UI goroutine and builds the
// target from the data the table is showing.
func (v *Transactions) terminateSelected() {
	if v.killer == nil {
		return
	}
	t, ok := v.SelectedTransaction()
	if !ok {
		return
	}
	req, err := TerminateTransactionRequest(t)
	if err != nil {
		if v.notify != nil {
			v.notify(err.Error())
		}
		return
	}
	v.killer.Request(req, func(KillOutcome) { v.refreshSoon() })
}

// refreshSoon asks the poller for a fresh snapshot; the view redraws when it
// arrives.
func (v *Transactions) refreshSoon() {
	if v.poller != nil {
		v.poller.Refresh()
	}
}
