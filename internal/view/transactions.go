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

// Transactions is the transaction monitor view.
type Transactions struct {
	*Browser[client.Transaction]
	engine       *rules.Engine
	queryHistory *client.QueryHistory
	notify       func(string) // shows a one-line message; called on the UI goroutine
	killer       *Killer
}

// SetNotify sets where one-line messages (such as the read-only refusal) go.
func (v *Transactions) SetNotify(f func(string)) { v.notify = f }

// SetKiller sets what handles t. Without one it does nothing.
func (v *Transactions) SetKiller(k *Killer) { v.killer = k }

// SetQueryHistory sets the shared query history, read to show per-transaction
// query counts. Recording happens once per snapshot in the App, not here.
func (v *Transactions) SetQueryHistory(h *client.QueryHistory) {
	v.queryHistory = h
}

// SetEngine sets the rules engine for violation indicators.
func (v *Transactions) SetEngine(e *rules.Engine) {
	v.engine = e
}

// NewTransactionsView creates a new Transactions view.
func NewTransactionsView(_ client.Source, poller watch.Feed) *Transactions {
	v := &Transactions{}
	v.Browser = newFedBrowser(&dao.Transactions{}, poller, ui.RestoreKeyOrClamp, func() render.Renderer[client.Transaction] {
		// Built for every paint: the violations are the engine's as of now, so a
		// mark is right even when only the filter or the order changed.
		r := render.Transactions{History: v.queryHistory}
		if v.engine != nil {
			r.Violated = v.engine.ViolatedPIDs()
		}
		return r
	})
	v.sortCol, v.sortAsc = "TXN AGE", false // longest first

	v.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if v.sortKey(event, map[rune]string{
			'P': "PID", 'U': "USER", 'A': "APP", 'S': "STATE", 'T': "TXN AGE", 'Q': "Q AGE", 'L': "LOCKS",
		}) {
			return nil
		}
		if event.Rune() == 't' {
			v.terminateSelected()
			return nil
		}
		return event
	})
	return v
}

// SelectedTransaction returns the transaction at the currently selected row.
func (v *Transactions) SelectedTransaction() (client.Transaction, bool) { return v.Selected() }

// terminateSelected terminates the session of the transaction selected right
// now, pinned to that transaction. It runs on the UI goroutine and builds the
// target from the data the table is showing.
func (v *Transactions) terminateSelected() {
	if v.killer == nil {
		return
	}
	t, ok := v.SelectedTransaction()
	if !ok {
		return
	}
	req, err := TerminateTransactionRequest(t)
	if err != nil {
		if v.notify != nil {
			v.notify(err.Error())
		}
		return
	}
	v.killer.Request(req, func(KillOutcome) { v.refreshSoon() })
}
