package views

import (
	"context"
	"errors"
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
	shown      []db.SlowQuery // rows on screen: data through the filter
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

// SetFetch replaces the row source, for specs that run the view without a
// database. Call it before Start.
func (v *SlowQueries) SetFetch(f func(context.Context) ([]db.SlowQuery, error)) { v.fetch = f }

// Load replaces the rows as a successful fetch would and redraws. It lets a
// caller that already holds the rows (and the specs) fill the view without a
// database; call it on the UI goroutine.
func (v *SlowQueries) Load(rows []db.SlowQuery) {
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
func (v *SlowQueries) SelectedQuery() (db.SlowQuery, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	if row < 1 || row > len(v.shown) {
		return db.SlowQuery{}, false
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
			v.table.SetCell(1+i, 0, tview.NewTableCell(escapeTags(line)).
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

		totalStr := formatMillis(s.TotalTime)
		meanStr := formatMillis(s.MeanTime)
		calls := fmt.Sprintf("%d", s.Calls)
		rowsStr := fmt.Sprintf("%d", rowsPerCall)
		hitStr := fmt.Sprintf("%.1f%%", s.HitRatio()*100)

		text := collapseSpace(s.Query)
		if s.Restricted() {
			text = restrictedLabel
		}

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{text, s.Database, s.User, calls, totalStr, meanStr, rowsStr, hitStr} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		values := []string{truncate(text, 80), orDash(s.Database), calls, totalStr, meanStr, rowsStr, hitStr}
		for col, val := range values {
			cell := tview.NewTableCell(val).SetTextColor(theme.ColorFg)
			switch col {
			case 0:
				// Query text goes through tview's tag parser; escape it so
				// bracketed literals render verbatim.
				cell.SetText(escapeTags(val)).SetExpansion(1)
				if s.Restricted() {
					cell.SetTextColor(colorMuted)
				}
			case 1:
				cell.SetText(escapeTags(val))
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

	reselect(v.table, sel, prevKey, keys)
}

// restrictedLabel is shown for a statement whose text the server withheld.
const restrictedLabel = db.InsufficientPrivilegeText + " (needs pg_read_all_stats)"

// slowKey identifies a statement across refreshes. The server hides the
// queryid of statements the role may not see, so those share a key per
// database and user; that is enough to keep a cursor near where it was.
func slowKey(s db.SlowQuery) string {
	return fmt.Sprintf("%d/%s/%s", s.QueryID, s.Database, s.User)
}
