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
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Connections is the connections view.
type Connections struct {
	table      *tview.Table
	db         client.Source
	fetch      func(context.Context) ([]client.ConnectionGroup, error)
	conns      []client.ConnectionGroup
	visible    []client.ConnectionGroup // the rows drawn, in order, after filtering
	filterText string
	status     fetchStatus
	health     health.Reporter
	mu         sync.Mutex
	ticker     *watch.Ticker
	clock      watch.Clock
	done       chan struct{}
}

// NewConnectionsView creates a new Connections view.
func NewConnectionsView(database client.Source, clock watch.Clock) *Connections {
	v := &Connections{
		table: tview.NewTable().
			SetSelectable(true, false).
			SetFixed(1, 0).
			SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		clock:  clock,
		fetch:  database.GetConnections,
		health: health.Discard,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *Connections) Table() *tview.Table { return v.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Connections) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// ItemCount returns the number of connection groups.
func (v *Connections) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.conns)
}

// Start begins the background refresh loop.
func (v *Connections) Start(app UI) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(0)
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
func (v *Connections) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SelectedUser returns the user from the currently selected connection group.
func (v *Connections) SelectedUser() (string, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.visible) {
		return "", false
	}
	return v.visible[idx].User, true
}

// SetFilter sets the filter text for searching across all columns.
func (v *Connections) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

func (v *Connections) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("sessions", err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.conns = data
	v.status.succeeded(time.Now())
}

func (v *Connections) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	selectedRow, _ := v.table.GetSelection()

	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"USER", "APPLICATION", "STATE", "COUNT"}
	for i, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if i == 1 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, i, cell)
	}

	v.visible = v.visible[:0]
	v.status.placeholder(v.table)

	filter := model1.ParseFilter(v.filterText)
	row := 1
	for _, c := range v.conns {
		count := fmt.Sprintf("%d", c.Count)

		if !filter.Match(c.User, c.App, c.State, count) {
			continue
		}

		v.visible = append(v.visible, c)
		color := tcell.ColorWhite
		v.table.SetCell(row, 0, tview.NewTableCell(c.User).SetTextColor(color))
		v.table.SetCell(row, 1, tview.NewTableCell(c.App).SetTextColor(color).SetExpansion(1))
		v.table.SetCell(row, 2, tview.NewTableCell(c.State).SetTextColor(color))
		v.table.SetCell(row, 3, tview.NewTableCell(count).SetTextColor(color))
		row++
	}

	if selectedRow > 0 && selectedRow < v.table.GetRowCount() {
		v.table.Select(selectedRow, 0)
	}
}
