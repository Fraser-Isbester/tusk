package view

import (
	"context"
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
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Tables is the tables view.
type Tables struct {
	table      *tview.Table
	db         client.Source
	fetch      func(context.Context) ([]client.TableInfo, error)
	data       []client.TableInfo
	filterText string
	status     fetchStatus
	health     health.Reporter
	mu         sync.Mutex
	ticker     *watch.Ticker
	clock      watch.Clock
	done       chan struct{}
}

// NewTablesView creates a new Tables view.
func NewTablesView(database client.Source, clock watch.Clock) *Tables {
	v := &Tables{
		table:  tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		clock:  clock,
		fetch:  database.GetTables,
		health: health.Discard,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *Tables) Table() *tview.Table { return v.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Tables) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// ItemCount returns the number of tables.
func (v *Tables) ItemCount() int { v.mu.Lock(); defer v.mu.Unlock(); return len(v.data) }

// Start begins the periodic refresh loop.
func (v *Tables) Start(app UI) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(30 * time.Second)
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
func (v *Tables) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SelectedTable returns the table info at the currently selected row.
func (v *Tables) SelectedTable() (client.TableInfo, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.data) {
		return client.TableInfo{}, false
	}
	return v.data[idx], true
}

// SetFilter sets the filter text for searching across all columns.
func (v *Tables) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

func (v *Tables) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("tables", err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.data = data
	v.status.succeeded(time.Now())
}

func (v *Tables) render() {
	v.mu.Lock()
	defer v.mu.Unlock()
	sel, _ := v.table.GetSelection()
	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"SCHEMA", "TABLE", "SIZE", "ROWS", "DEAD%", "SEQ/IDX", "LAST VAC"}
	for col, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 1 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}

	v.status.placeholder(v.table)

	row := 1
	for _, t := range v.data {
		// Dead tuple percentage
		var deadPct float64
		total := t.LiveTuples + t.DeadTuples
		if total > 0 {
			deadPct = float64(t.DeadTuples) / float64(total) * 100
		}
		deadStr := fmt.Sprintf("%.1f%%", deadPct)

		// Seq/Idx scan ratio
		var seqIdx string
		if t.IdxScan == 0 {
			seqIdx = "seq only"
		} else {
			seqIdx = fmt.Sprintf("%d/%d", t.SeqScan, t.IdxScan)
		}

		// Last vacuum
		lastVac := render.TimeAgo(t.LastVacuum)
		if t.LastAutoVacuum != nil && (t.LastVacuum == nil || t.LastAutoVacuum.After(*t.LastVacuum)) {
			lastVac = render.TimeAgo(t.LastAutoVacuum)
		}

		sizeStr := render.FormatSize(t.TotalSize)
		rows := fmt.Sprintf("%d", t.LiveTuples)

		filter := model1.ParseFilter(v.filterText)
		if !filter.Match(t.Schema, t.Name, sizeStr, rows, deadStr, seqIdx, lastVac) {
			continue
		}

		// Row color
		var rowColor tcell.Color
		switch {
		case deadPct > 10:
			rowColor = theme.ColorRed
		case deadPct > 5:
			rowColor = theme.ColorYellow
		default:
			rowColor = theme.ColorFg
		}

		values := []string{
			t.Schema,
			t.Name,
			sizeStr,
			rows,
			deadStr,
			seqIdx,
			lastVac,
		}
		for col, val := range values {
			cell := tview.NewTableCell(val).SetTextColor(rowColor)
			if col == 1 {
				cell.SetExpansion(1)
			}
			v.table.SetCell(row, col, cell)
		}
		row++
	}

	if sel > 0 && sel < v.table.GetRowCount() {
		v.table.Select(sel, 0)
	}
}
