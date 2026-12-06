package views

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Transactions is the transaction monitor view.
type Transactions struct {
	table        *tview.Table
	db           *db.DB
	data         []db.Transaction
	completed    []db.Transaction
	visibleData  []db.Transaction
	engine       *rules.Engine
	filterText   string
	queryHistory *db.QueryHistory
	prevPIDs     map[int]db.Transaction
	sortCol      string
	sortAsc      bool
	poller       snapshot.Feed
	notify       func(string) // shows a one-line message; called on the UI goroutine
	killer       *Killer
	app          *tview.Application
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
func (v *Transactions) SetQueryHistory(h *db.QueryHistory) {
	v.queryHistory = h
}

// SetEngine sets the rules engine for violation indicators.
func (v *Transactions) SetEngine(e *rules.Engine) {
	v.engine = e
}

// NewTransactionsView creates a new Transactions view.
func NewTransactionsView(database *db.DB, poller snapshot.Feed) *Transactions {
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
func (v *Transactions) Start(app *tview.Application) {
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

func (v *Transactions) sortData(data []db.Transaction) {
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
func (v *Transactions) update(snap snapshot.Snapshot) {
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

	v.prevPIDs = make(map[int]db.Transaction)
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
	var want db.TargetKey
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
		txnAge := formatDuration(txn.XactDuration)
		qAge := formatDuration(txn.QueryDuration)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{pid, txn.User, txn.App, txn.State, txnAge, qAge} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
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
				violStr = viol.RuleName + " " + violationIcon(viol)
				violCol = violationColor(violatedPIDs, txn.PID)
			}
		}
		v.table.SetCell(row, 8, tview.NewTableCell(violStr).SetTextColor(violCol))
		row++
	}

	// Completed transactions in grey
	for _, txn := range v.completed {
		if txn.User == "(system)" {
			continue
		}
		pid := fmt.Sprintf("%d", txn.PID)
		txnAge := formatDuration(txn.XactDuration)
		qAge := formatDuration(txn.QueryDuration)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{pid, txn.User, txn.App, "completed", txnAge, qAge} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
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

	if r := restoreRow(sel, haveWant, want, len(v.visibleData), func(i int) db.TargetKey { return txnKey(v.visibleData[i]) }); r > 0 {
		v.table.Select(r, 0)
	}
}

// txnKey is the identity of a row: the session and its transaction.
func txnKey(t db.Transaction) db.TargetKey { return db.TransactionTarget(t.ID(), t.XactStart).Key() }

// SelectedTransaction returns the transaction at the currently selected row.
func (v *Transactions) SelectedTransaction() (db.Transaction, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.visibleData) {
		return db.Transaction{}, false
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
