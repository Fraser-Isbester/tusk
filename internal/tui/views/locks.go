package views

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Locks is the lock contention view.
type Locks struct {
	table      *tview.Table
	db         db.Source
	data       []db.Lock
	filterText string
	poller     snapshot.Feed
	status     fetchStatus
	mu         sync.Mutex
	done       chan struct{}
}

// NewLocksView creates a new Locks view.
func NewLocksView(database db.Source, poller snapshot.Feed) *Locks {
	v := &Locks{
		table:  tview.NewTable().SetSelectable(true, false).SetFixed(1, 0).SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		poller: poller,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Rune() == 't' {
			v.terminateBlocker()
			return nil
		}
		return event
	})
	return v
}

// Table returns the underlying tview.Table.
func (v *Locks) Table() *tview.Table { return v.table }

// ItemCount returns the number of lock entries.
func (v *Locks) ItemCount() int { v.mu.Lock(); defer v.mu.Unlock(); return len(v.data) }

// Start subscribes to the shared snapshot stream.
func (v *Locks) Start(app *tview.Application) {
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
func (v *Locks) Stop() {
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// SelectedLock returns the lock info at the currently selected row.
func (v *Locks) SelectedLock() (db.Lock, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.data) {
		return db.Lock{}, false
	}
	return v.data[idx], true
}

// SetFilter sets the filter text for searching across all columns.
func (v *Locks) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// update stores the snapshot's locks. A failed fetch keeps the previous data.
func (v *Locks) update(snap snapshot.Snapshot) {
	if snap.LocksErr != nil {
		v.mu.Lock()
		v.status.failed(snap.LocksErr)
		v.mu.Unlock()
		return
	}
	v.mu.Lock()
	v.data = snap.Locks
	v.status.succeeded(snap.At)
	v.mu.Unlock()
}

func (v *Locks) render() {
	v.mu.Lock()
	defer v.mu.Unlock()
	sel, _ := v.table.GetSelection()
	v.table.Clear()
	v.status.decorate(v.table)

	headers := []string{"BLOCKED", "BLOCKER", "TYPE", "MODE", "WAIT", "BLOCKER APP"}
	for col, h := range headers {
		cell := tview.NewTableCell(h).
			SetTextColor(theme.ColorTableHeader).
			SetAttributes(tcell.AttrBold).
			SetSelectable(false)
		if col == 5 {
			cell.SetExpansion(1)
		}
		v.table.SetCell(0, col, cell)
	}

	v.status.placeholder(v.table)

	row := 1
	for _, l := range v.data {
		blockedPid := fmt.Sprintf("%d", l.BlockedPID)
		blockerPid := fmt.Sprintf("%d", l.BlockingPID)
		wait := formatDuration(l.WaitDuration)

		if v.filterText != "" {
			match := false
			searchText := strings.ToLower(v.filterText)
			for _, val := range []string{blockedPid, blockerPid, l.LockType, l.Mode, wait, l.BlockingApp} {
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
			blockedPid,
			blockerPid,
			l.LockType,
			l.Mode,
			wait,
			l.BlockingApp,
		}
		for col, val := range values {
			cell := tview.NewTableCell(val).SetTextColor(theme.ColorYellow)
			if col == 5 {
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

func (v *Locks) terminateBlocker() {
	row, _ := v.table.GetSelection()
	if row < 1 || row >= v.table.GetRowCount() {
		return
	}
	blockerCell := v.table.GetCell(row, 1)
	if blockerCell == nil {
		return
	}
	var pid int
	if _, err := fmt.Sscanf(blockerCell.Text, "%d", &pid); err != nil {
		return
	}
	go func() {
		ctx := context.Background()
		_ = v.db.TerminateBackend(ctx, pid)
		v.poller.Refresh()
	}()
}
