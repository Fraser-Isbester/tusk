package view

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// SlowQueries is the slow queries view.
type SlowQueries struct {
	table      *tview.Table
	db         client.Source
	fetch      func(context.Context) ([]client.SlowQuery, error)
	data       []client.SlowQuery
	shown      []client.SlowQuery // rows on screen: data through the filter
	filterText string
	status     fetchStatus
	health     health.Reporter
	mu         sync.Mutex
	ticker     *watch.Ticker
	clock      watch.Clock
	done       chan struct{}
}

// NewSlowQueriesView creates a new SlowQueries view.
func NewSlowQueriesView(database client.Source, clock watch.Clock) *SlowQueries {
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
func (v *SlowQueries) Start(app UI) {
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

// SetFetch replaces the row source, for specs that run the view without a
// database. Call it before Start.
func (v *SlowQueries) SetFetch(f func(context.Context) ([]client.SlowQuery, error)) { v.fetch = f }

// Load replaces the rows as a successful fetch would and redraws. It lets a
// caller that already holds the rows (and the specs) fill the view without a
// database; call it on the UI goroutine.
func (v *SlowQueries) Load(rows []client.SlowQuery) {
	v.mu.Lock()
	v.data = rows
	v.status.succeeded(time.Now())
	v.mu.Unlock()
	v.render()
}

// SetFilter sets the filter text for searching across all columns.
func (v *SlowQueries) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// SelectedQuery returns the statement at the selected row.
func (v *SlowQueries) SelectedQuery() (client.SlowQuery, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row > len(v.shown) {
		return client.SlowQuery{}, false
	}
	return v.shown[row-1], true
}

func (v *SlowQueries) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	// A server without pg_stat_statements answered fine: that is a missing
	// feature the view explains itself, not a connection problem, so it must
	// not paint the connection indicator as degraded.
	if isExtensionMissing(err) {
		v.health.Report("slow queries", nil)
	} else {
		v.health.Report("slow queries", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.data = data
	v.status.succeeded(time.Now())
}

func isExtensionMissing(err error) bool {
	var ext health.ExtensionError
	return errors.As(err, &ext)
}

// extensionHelp is shown in place of the table when pg_stat_statements is not
// usable and nothing has ever loaded. Both causes (not created in this
// database, created but not preloaded) end in the same fix.
var extensionHelp = []string{
	"pg_stat_statements is not available on this server.",
	"",
	"It records per-statement timing and is what this view reads. To enable it:",
	"",
	"  1. Add it to shared_preload_libraries in postgresql.conf:",
	"       shared_preload_libraries = 'pg_stat_statements'",
	"  2. Restart PostgreSQL. A reload is not enough.",
	"  3. In the database tusk connects to, run:",
	"       CREATE EXTENSION pg_stat_statements;",
	"",
	"Managed services (RDS, Cloud SQL, ...) set the preload through their parameter groups or flags.",
}

func (v *SlowQueries) render() {
	v.mu.Lock()
	defer v.mu.Unlock()
	sel, _ := v.table.GetSelection()
	var prevKey string
	if sel >= 1 && sel <= len(v.shown) {
		prevKey = slowKey(v.shown[sel-1])
	}
	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"QUERY", "DB", "CALLS", "TOTAL", "MEAN", "ROWS/CALL", "HIT%"}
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

	v.shown = v.shown[:0]
	if v.status.err != nil && !v.status.loaded() && isExtensionMissing(v.status.err) {
		for i, line := range extensionHelp {
			color := theme.ColorFg
			if i == 0 {
				color = theme.ColorYellow
			}
			v.table.SetCell(1+i, 0, tview.NewTableCell(render.EscapeTags(line)).
				SetTextColor(color).SetSelectable(false).SetExpansion(1))
		}
		return
	}
	v.status.placeholder(v.table)

	var keys []string
	row := 1
	for _, s := range v.data {
		rowsPerCall := int64(0)
		if s.Calls > 0 {
			rowsPerCall = s.Rows / s.Calls
		}

		totalStr := render.FormatMillis(s.TotalTime)
		meanStr := render.FormatMillis(s.MeanTime)
		calls := fmt.Sprintf("%d", s.Calls)
		rowsStr := fmt.Sprintf("%d", rowsPerCall)
		hitStr := fmt.Sprintf("%.1f%%", s.HitRatio()*100)

		text := render.CollapseSpace(s.Query)
		if s.Restricted() {
			text = restrictedLabel
		}

		filter := model1.ParseFilter(v.filterText)
		if !filter.Match(text, s.Database, s.User, calls, totalStr, meanStr, rowsStr, hitStr) {
			continue
		}

		values := []string{render.Truncate(text, 80), render.OrDash(s.Database), calls, totalStr, meanStr, rowsStr, hitStr}
		for col, val := range values {
			cell := tview.NewTableCell(val).SetTextColor(theme.ColorFg)
			switch col {
			case 0:
				// Query text goes through tview's tag parser; escape it so
				// bracketed literals render verbatim.
				cell.SetText(render.EscapeTags(val)).SetExpansion(1)
				if s.Restricted() {
					cell.SetTextColor(render.ColorMuted)
				}
			case 1:
				cell.SetText(render.EscapeTags(val))
			}
			v.table.SetCell(row, col, cell)
		}
		v.shown = append(v.shown, s)
		keys = append(keys, slowKey(s))
		row++
	}

	if row == 1 && v.status.err == nil && v.status.loaded() {
		if v.filterText != "" {
			noteRow(v.table, "No statements match the filter.")
		} else {
			noteRow(v.table, "pg_stat_statements has not recorded any statements yet.")
		}
	}

	ui.Reselect(v.table, sel, prevKey, keys)
}

// restrictedLabel is shown for a statement whose text the server withheld.
const restrictedLabel = client.InsufficientPrivilegeText + " (needs pg_read_all_stats)"

// slowKey identifies a statement across refreshes. The server hides the
// queryid of statements the role may not see, so those share a key per
// database and user; that is enough to keep a cursor near where it was.
func slowKey(s client.SlowQuery) string {
	return fmt.Sprintf("%d/%s/%s", s.QueryID, s.Database, s.User)
}
