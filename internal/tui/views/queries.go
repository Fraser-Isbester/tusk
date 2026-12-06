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

// Queries is the active queries view.
type Queries struct {
	table       *tview.Table
	db          *db.DB
	queries     []db.Query
	completed   []db.Query // recently finished queries shown in grey
	visibleData []db.Query
	engine      *rules.Engine
	userFilter  string
	filterText  string
	prevPIDs    map[int]db.Query // previous poll's active queries
	sortCol     string           // column name to sort by, "" for default
	sortAsc     bool             // true=ascending, false=descending
	poller      snapshot.Feed
	notify      func(string) // shows a one-line message; called on the UI goroutine
	killer      *Killer
	app         *tview.Application
	status      fetchStatus
	mu          sync.Mutex
	done        chan struct{}
}

// SetNotify sets where one-line messages (such as the read-only refusal) go.
func (v *Queries) SetNotify(f func(string)) { v.notify = f }

// SetKiller sets what handles c and t. Without one they do nothing.
func (v *Queries) SetKiller(k *Killer) { v.killer = k }

// killSelected builds the request from the row selected right now and hands it
// to the killer. It runs on the UI goroutine; the target comes from the data
// the table is showing, not from a later lookup by PID.
func (v *Queries) killSelected(action KillAction) {
	if v.killer == nil {
		return
	}
	q, ok := v.SelectedQuery()
	if !ok {
		return
	}
	build := CancelQueryRequest
	if action == KillTerminate {
		build = TerminateQueryRequest
	}
	req, err := build(q)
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
func (v *Queries) refreshSoon() {
	if v.poller != nil {
		v.poller.Refresh()
	}
}

// NewQueriesView creates a new Queries view.
func NewQueriesView(database *db.DB, poller snapshot.Feed) *Queries {
	v := &Queries{
		table: tview.NewTable().
			SetSelectable(true, false).
			SetFixed(1, 0).
			SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		poller: poller,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)

	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		// Sort keys (Shift+letter) — toggle sort column
		if event.Modifiers()&tcell.ModShift != 0 {
			col := ""
			switch event.Key() {
			case tcell.KeyRune:
				switch event.Rune() {
				case 'P':
					col = "PID"
				case 'U':
					col = "USER"
				case 'A':
					col = "APP"
				case 'S':
					col = "STATE"
				case 'D':
					col = "DURATION"
				case 'W':
					col = "WAIT"
				}
			}
			if col != "" {
				v.toggleSort(col)
				return nil
			}
		}

		// Action keys
		switch event.Rune() {
		case 'c':
			v.killSelected(KillCancel)
			return nil
		case 't':
			v.killSelected(KillTerminate)
			return nil
		}
		return event
	})

	return v
}

// Table returns the underlying tview.Table.
func (v *Queries) Table() *tview.Table { return v.table }

// ItemCount returns the number of visible queries.
func (v *Queries) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	count := 0
	for _, q := range v.queries {
		if q.User != "(system)" {
			count++
		}
	}
	return count
}

// Start subscribes to the shared snapshot stream.
func (v *Queries) Start(app *tview.Application) {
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
func (v *Queries) Stop() {
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// update folds a snapshot into the view's state. A failed fetch keeps the
// previous data (and completed-tracking state) rather than showing it empty.
func (v *Queries) update(snap snapshot.Snapshot) {
	if snap.QueriesErr != nil {
		v.mu.Lock()
		v.status.failed(snap.QueriesErr)
		v.mu.Unlock()
		return
	}
	// The view sorts its slice in place on render; copy so the snapshot shared
	// with other consumers is never mutated.
	queries := slices.Clone(snap.Queries)

	// Build set of currently active PIDs
	currentPIDs := make(map[int]bool)
	for _, q := range queries {
		if q.State == "active" {
			currentPIDs[q.PID] = true
		}
	}

	v.mu.Lock()

	// Detect queries that were active last poll but aren't anymore → completed
	if v.prevPIDs != nil {
		for pid, prev := range v.prevPIDs {
			if !currentPIDs[pid] && prev.User != "(system)" {
				prev.State = "completed"
				v.completed = append(v.completed, prev)
			}
		}
	}

	// Keep only the last 20 completed entries
	if len(v.completed) > 20 {
		v.completed = v.completed[len(v.completed)-20:]
	}

	// Store current active queries for next comparison
	v.prevPIDs = make(map[int]db.Query)
	for _, q := range queries {
		if q.State == "active" {
			v.prevPIDs[q.PID] = q
		}
	}

	v.queries = queries
	v.status.succeeded(snap.At)
	v.mu.Unlock()
}

func (v *Queries) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	selectedRow, _ := v.table.GetSelection()
	var want db.TargetKey
	haveWant := selectedRow >= 1 && selectedRow-1 < len(v.visibleData)
	if haveWant {
		want = queryKey(v.visibleData[selectedRow-1])
	}

	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"PID", "USER", "APP", "QHASH", "STATE", "WAIT", "DURATION", "STMTS", "BLOCKED", "RULES"}

	// Sort indicator in headers
	for i, h := range headers {
		if h == v.sortCol {
			arrow := "▲"
			if !v.sortAsc {
				arrow = "▼"
			}
			headers[i] = h + " " + arrow
		}
	}

	// Sort active queries
	v.sortQueries(v.queries)

	// Get violated PIDs for this tick
	var violatedPIDs map[int]rules.Violation
	if v.engine != nil {
		violatedPIDs = v.engine.ViolatedPIDs()
	}
	for i, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if i == 2 || i == 5 { // APP and WAIT expand
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, i, cell)
	}

	v.visibleData = v.visibleData[:0]
	v.status.placeholder(v.table)

	row := 1
	for _, q := range v.queries {
		if q.User == "(system)" {
			continue
		}
		// Only show actively running queries.
		if q.State != "active" {
			continue
		}
		if v.userFilter != "" && q.User != v.userFilter {
			continue
		}
		pid := fmt.Sprintf("%d", q.PID)
		wait := q.WaitEventType
		if q.WaitEvent != "" {
			wait += ":" + q.WaitEvent
		}
		durStr := ""
		if q.Duration > 0 && q.State == "active" {
			durStr = formatDuration(q.Duration)
		}

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{pid, q.User, q.App, q.Database, q.State, wait, durStr} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		// Only rows that are drawn count, so row N of the table is
		// visibleData[N-1] whatever the filter hides.
		v.visibleData = append(v.visibleData, q)

		qhash := ""
		if q.QueryID != 0 {
			qhash = fmt.Sprintf("%x", uint64(q.QueryID)) //nolint:gosec // display-only hex truncation
			if len(qhash) > 8 {
				qhash = qhash[:8]
			}
		}

		color := theme.ColorFg
		v.table.SetCell(row, 0, tview.NewTableCell(pid).SetTextColor(color))
		v.table.SetCell(row, 1, tview.NewTableCell(q.User).SetTextColor(color))
		v.table.SetCell(row, 2, tview.NewTableCell(q.App).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 3, tview.NewTableCell(qhash).SetTextColor(theme.ColorDim))
		v.table.SetCell(row, 4, tview.NewTableCell(q.State).SetTextColor(color))
		v.table.SetCell(row, 5, tview.NewTableCell(wait).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 6, tview.NewTableCell(durStr).SetTextColor(color))

		stmtCount := countStatements(q.QueryText)
		v.table.SetCell(row, 7, tview.NewTableCell(fmt.Sprintf("%d", stmtCount)).SetTextColor(color))

		blockedStr := ""
		if q.BlockedBy > 0 {
			blockedStr = fmt.Sprintf("%d", q.BlockedBy)
		}
		v.table.SetCell(row, 8, tview.NewTableCell(blockedStr).SetTextColor(color))

		ruleStr := ""
		if viol, ok := violatedPIDs[q.PID]; ok {
			ruleStr = viol.RuleName + " " + violationIcon(viol)
		}
		v.table.SetCell(row, 9, tview.NewTableCell(ruleStr).SetTextColor(violationColor(violatedPIDs, q.PID)))
		row++
	}

	// Render completed queries in grey below active ones
	for _, q := range v.completed {
		if v.userFilter != "" && q.User != v.userFilter {
			continue
		}

		pid := fmt.Sprintf("%d", q.PID)
		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{pid, q.User, q.App, q.Database, "completed"} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		v.visibleData = append(v.visibleData, q)
		grey := theme.ColorDim

		durStr := ""
		if q.Duration > 0 {
			durStr = formatDuration(q.Duration)
		}

		qhash := ""
		if q.QueryID != 0 {
			qhash = fmt.Sprintf("%x", uint64(q.QueryID)) //nolint:gosec // display-only hex truncation
			if len(qhash) > 8 {
				qhash = qhash[:8]
			}
		}

		v.table.SetCell(row, 0, tview.NewTableCell(pid).SetTextColor(grey))
		v.table.SetCell(row, 1, tview.NewTableCell(q.User).SetTextColor(grey))
		v.table.SetCell(row, 2, tview.NewTableCell(q.App).SetTextColor(grey).SetExpansion(1))
		v.table.SetCell(row, 3, tview.NewTableCell(qhash).SetTextColor(grey))
		v.table.SetCell(row, 4, tview.NewTableCell("completed").SetTextColor(grey))
		v.table.SetCell(row, 5, tview.NewTableCell("").SetTextColor(grey).SetExpansion(1))
		v.table.SetCell(row, 6, tview.NewTableCell(durStr).SetTextColor(grey))
		stmtCount := countStatements(q.QueryText)
		v.table.SetCell(row, 7, tview.NewTableCell(fmt.Sprintf("%d", stmtCount)).SetTextColor(grey))
		v.table.SetCell(row, 8, tview.NewTableCell("").SetTextColor(grey))
		v.table.SetCell(row, 9, tview.NewTableCell("").SetTextColor(grey))
		row++
	}

	if r := restoreRow(selectedRow, haveWant, want, len(v.visibleData), func(i int) db.TargetKey { return queryKey(v.visibleData[i]) }); r > 0 {
		v.table.Select(r, 0)
	}
}

// queryKey is the identity of a row: the session and the statement.
func queryKey(q db.Query) db.TargetKey { return db.QueryTarget(q.ID(), q.QueryStart).Key() }

// SelectedQuery returns the query at the currently selected row.
func (v *Queries) SelectedQuery() (db.Query, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.visibleData) {
		return db.Query{}, false
	}
	return v.visibleData[idx], true
}

// SetFilter sets the filter text for searching across all columns.
func (v *Queries) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// SetUserFilter restricts the view to queries from a specific user.
func (v *Queries) SetUserFilter(user string) {
	v.mu.Lock()
	v.userFilter = user
	v.mu.Unlock()
}

func (v *Queries) toggleSort(col string) {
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

func (v *Queries) sortQueries(queries []db.Query) {
	if v.sortCol == "" {
		return
	}
	sort.SliceStable(queries, func(i, j int) bool {
		var less bool
		switch v.sortCol {
		case "PID":
			less = queries[i].PID < queries[j].PID
		case "USER":
			less = queries[i].User < queries[j].User
		case "APP":
			less = queries[i].App < queries[j].App
		case "STATE":
			less = queries[i].State < queries[j].State
		case "DURATION":
			less = queries[i].Duration < queries[j].Duration
		case "WAIT":
			a := queries[i].WaitEventType + queries[i].WaitEvent
			b := queries[j].WaitEventType + queries[j].WaitEvent
			less = a < b
		default:
			return false
		}
		if !v.sortAsc {
			return !less
		}
		return less
	})
}

// SetEngine sets the rules engine for violation indicators.
func (v *Queries) SetEngine(e *rules.Engine) {
	v.engine = e
}
