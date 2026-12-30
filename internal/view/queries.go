package view

import (
	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Queries is the active queries view.
type Queries struct {
	*Browser[client.Query]
	engine     *rules.Engine
	userFilter string
	notify     func(string) // shows a one-line message; called on the UI goroutine
	killer     *Killer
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

// NewQueriesView creates a new Queries view.
func NewQueriesView(_ client.Source, poller watch.Feed) *Queries {
	v := &Queries{}
	v.Browser = newFedBrowser(&dao.Queries{}, poller, ui.RestoreKeyOrClamp, func() render.Renderer[client.Query] {
		// Built for every paint, with mu held: the user filter is read under the
		// lock it is set under, and the violations are the engine's as of now, so
		// a mark is right even when only the filter or the order changed.
		r := render.Queries{User: v.userFilter}
		if v.engine != nil {
			r.Violated = v.engine.ViolatedPIDs()
		}
		return r
	})

	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if v.sortKey(event, map[rune]string{
			'P': "PID", 'U': "USER", 'A': "APP", 'S': "STATE", 'D': "DURATION", 'W': "WAIT",
		}) {
			return nil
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

// ItemCount returns the number of sessions last read that are not the
// server's own, whatever their state and whatever the filter hides.
func (v *Queries) ItemCount() int {
	// A paint sorts these rows in place, and holds the same lock while it does.
	v.mu.Lock()
	defer v.mu.Unlock()
	count := 0
	for _, q := range v.model.Rows() {
		if q.User != "(system)" {
			count++
		}
	}
	return count
}

// SelectedQuery returns the query at the currently selected row.
func (v *Queries) SelectedQuery() (client.Query, bool) { return v.Selected() }

// SetUserFilter restricts the view to queries from a specific user.
func (v *Queries) SetUserFilter(user string) {
	v.mu.Lock()
	v.userFilter = user
	v.mu.Unlock()
}

// SetEngine sets the rules engine for violation indicators.
func (v *Queries) SetEngine(e *rules.Engine) {
	v.engine = e
}
