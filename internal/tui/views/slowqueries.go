package views

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// SlowQueries is the slow queries view.
type SlowQueries struct {
	table      *tview.Table
	db         *db.DB
	fetch      func(context.Context) ([]db.SlowQuery, error)
	data       []db.SlowQuery
	filterText string
	status     fetchStatus
	health     health.Reporter
	mu         sync.Mutex
	ticker     *refresh.Ticker
	clock      refresh.Clock
	done       chan struct{}
}

// NewSlowQueriesView creates a new SlowQueries view.
func NewSlowQueriesView(database *db.DB, clock refresh.Clock) *SlowQueries {
	v := &SlowQueries{
		table:  tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		clock:  clock,
		fetch:  database.GetSlowQueries,
		health: health.Discard,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *SlowQueries) Table() *tview.Table { return v.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *SlowQueries) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// ItemCount returns the number of slow queries.
func (v *SlowQueries) ItemCount() int { v.mu.Lock(); defer v.mu.Unlock(); return len(v.data) }

// Start begins the periodic refresh loop.
func (v *SlowQueries) Start(app *tview.Application) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(10 * time.Second)
	v.done, v.ticker = done, ticker
	go func() {
		v.refresh()
		app.QueueUpdateDraw(func() { v.render() })
		for {
			select {
			case <-ticker.C:
				v.refresh()
				app.QueueUpdateDraw(func() { v.render() })
			case <-done:
				return
			}
		}
	}()
}

// Stop stops the periodic refresh loop.
func (v *SlowQueries) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SetFilter sets the filter text for searching across all columns.
func (v *SlowQueries) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

func (v *SlowQueries) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("slow queries", err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.data = data
	v.status.succeeded(time.Now())
}

func (v *SlowQueries) render() {
	v.mu.Lock()
	defer v.mu.Unlock()
	sel, _ := v.table.GetSelection()
	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"QUERY", "CALLS", "TOTAL", "MEAN", "ROWS/CALL", "HIT%"}
	for col, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 0 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}

	v.status.placeholder(v.table)

	row := 1
	for _, s := range v.data {
		rowsPerCall := int64(0)
		if s.Calls > 0 {
			rowsPerCall = s.Rows / s.Calls
		}

		var totalStr string
		if s.TotalTime >= 1000 {
			totalStr = formatDuration(time.Duration(s.TotalTime) * time.Millisecond)
		} else {
			totalStr = fmt.Sprintf("%.0fms", s.TotalTime)
		}

		var meanStr string
		if s.MeanTime >= 1000 {
			meanStr = formatDuration(time.Duration(s.MeanTime) * time.Millisecond)
		} else {
			meanStr = fmt.Sprintf("%.0fms", s.MeanTime)
		}

		calls := fmt.Sprintf("%d", s.Calls)
		rowsStr := fmt.Sprintf("%d", rowsPerCall)
		hitStr := fmt.Sprintf("%.1f%%", s.HitRatio*100)
		queryStr := truncate(s.Query, 80)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{queryStr, calls, totalStr, meanStr, rowsStr, hitStr} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		values := []string{
			queryStr,
			calls,
			totalStr,
			meanStr,
			rowsStr,
			hitStr,
		}
		for col, val := range values {
			cell := tview.NewTableCell(val).SetTextColor(theme.ColorFg)
			if col == 0 {
				// Query text goes through tview's tag parser; escape it so
				// bracketed literals render verbatim.
				cell.SetText(escapeTags(val)).SetExpansion(1)
			}
			v.table.SetCell(row, col, cell)
		}
		row++
	}

	if sel > 0 && sel < v.table.GetRowCount() {
		v.table.Select(sel, 0)
	}
}
