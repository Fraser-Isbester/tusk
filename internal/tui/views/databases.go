package views

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Databases is the databases view.
type Databases struct {
	table      *tview.Table
	db         *db.DB
	databases  []db.DatabaseInfo
	filterText string
	mu         sync.Mutex
	ticker     *refresh.Ticker
	clock      refresh.Clock
	done       chan struct{}
}

// NewDatabasesView creates a new Databases view.
func NewDatabasesView(database *db.DB, clock refresh.Clock) *Databases {
	v := &Databases{
		table: tview.NewTable().
			SetSelectable(true, false).
			SetFixed(1, 0).
			SetSelectedStyle(theme.SelectedStyle),
		db:    database,
		clock: clock,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *Databases) Table() *tview.Table { return v.table }

// ItemCount returns the number of databases.
func (v *Databases) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.databases)
}

// Start begins the background refresh loop.
func (v *Databases) Start(app *tview.Application) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(5 * time.Second)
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

// Stop stops the background refresh loop.
func (v *Databases) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SetFilter sets the filter text for searching across all columns.
func (v *Databases) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

func (v *Databases) refresh() {
	ctx := context.Background()
	databases, err := v.db.GetDatabases(ctx)
	if err != nil {
		return
	}
	v.mu.Lock()
	v.databases = databases
	v.mu.Unlock()
}

func (v *Databases) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	selectedRow, _ := v.table.GetSelection()

	v.table.Clear()

	headers := []string{"NAME", "SIZE", "OWNER"}
	for i, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if i == 0 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, i, cell)
	}

	row := 1
	for _, d := range v.databases {
		sizeStr := formatSize(d.Size)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{d.Name, sizeStr, d.Owner} {
				if strings.Contains(strings.ToLower(val), searchText) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		color := tcell.ColorWhite
		v.table.SetCell(row, 0, tview.NewTableCell(d.Name).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 1, tview.NewTableCell(sizeStr).SetTextColor(color))
		v.table.SetCell(row, 2, tview.NewTableCell(d.Owner).SetTextColor(color))
		row++
	}

	if selectedRow > 0 && selectedRow < v.table.GetRowCount() {
		v.table.Select(selectedRow, 0)
	}
}
