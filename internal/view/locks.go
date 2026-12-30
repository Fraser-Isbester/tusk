package view

import (
	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Locks is the lock contention view.
type Locks struct {
	*Browser[client.Lock]
	notify func(string) // shows a one-line message; called on the UI goroutine
	killer *Killer
}

// SetNotify sets where one-line messages (such as the read-only refusal) go.
func (v *Locks) SetNotify(f func(string)) { v.notify = f }

// SetKiller sets what handles t. Without one it does nothing.
func (v *Locks) SetKiller(k *Killer) { v.killer = k }

// NewLocksView creates a new Locks view.
func NewLocksView(_ client.Source, poller watch.Feed) *Locks {
	v := &Locks{Browser: newFedBrowser(dao.Locks{}, poller, ui.RestoreKeyOrClamp,
		func() render.Renderer[client.Lock] { return render.Locks{} })}
	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Rune() == 't' {
			v.terminateBlocker()
			return nil
		}
		return event
	})
	return v
}

// SelectedLock returns the lock info at the currently selected row.
func (v *Locks) SelectedLock() (client.Lock, bool) { return v.Selected() }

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
