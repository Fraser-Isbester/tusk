package views

import (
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
	db         *db.DB
	data       []db.Lock
	visible    []db.Lock // the rows drawn, in order, after filtering
	filterText string
	poller     snapshot.Feed
	notify     func(string) // shows a one-line message; called on the UI goroutine
	killer     *Killer
	app        *tview.Application
	status     fetchStatus
	mu         sync.Mutex
	done       chan struct{}
}

// SetNotify sets where one-line messages (such as the read-only refusal) go.
func (v *Locks) SetNotify(f func(string)) { v.notify = f }

// SetKiller sets what handles t. Without one it does nothing.
func (v *Locks) SetKiller(k *Killer) { v.killer = k }

// NewLocksView creates a new Locks view.
func NewLocksView(database *db.DB, poller snapshot.Feed) *Locks {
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
func (v *Locks) Stop() {
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// lockKey is the identity of a row: who waits on whom, for what.
type lockKey struct {
	blocked, blocking db.BackendKey
	xact              int64
	lockType, mode    string
}

func keyOfLock(l db.Lock) lockKey {
	return lockKey{l.BlockedID().Key(), l.BlockingID().Key(), l.BlockingXactStart.UnixMicro(), l.LockType, l.Mode}
}

// SelectedLock returns the lock info at the currently selected row.
func (v *Locks) SelectedLock() (db.Lock, bool) {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	idx := row - 1
	if idx < 0 || idx >= len(v.visible) {
		return db.Lock{}, false
	}
	return v.visible[idx], true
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
	var want lockKey
	haveWant := sel >= 1 && sel-1 < len(v.visible)
	if haveWant {
		want = keyOfLock(v.visible[sel-1])
	}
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

	v.visible = v.visible[:0]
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

		v.visible = append(v.visible, l)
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

	if r := restoreRow(sel, haveWant, want, len(v.visible), func(i int) lockKey { return keyOfLock(v.visible[i]) }); r > 0 {
		v.table.Select(r, 0)
	}
}

// terminateBlocker terminates the blocking session of the lock row selected
// right now. It runs on the UI goroutine and builds the target from the data
// the table is showing.
func (v *Locks) terminateBlocker() {
	if v.killer == nil {
		return
	}
	l, ok := v.SelectedLock()
	if !ok {
		return
	}
	req, err := TerminateBlockerRequest(l)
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
func (v *Locks) refreshSoon() {
	if v.poller != nil {
		v.poller.Refresh()
	}
}
