package tui

import (
	"context"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// explainPage is the name of the explain detail page. Only one is open at a
// time; opening another replaces it.
const explainPage = "explain-detail"

// WithExplainer replaces what plans statements (by default the connection
// pool), for specs.
func WithExplainer(e views.Explainer) Option {
	return func(o *options) { o.explainer = e }
}

// WithExplain turns EXPLAIN from the list views on or off (the `explain:`
// setting). The default is on. Off hides the hint and leaves the e key to the
// view underneath.
func WithExplain(on bool) Option {
	return func(o *options) { o.explainOff = !on }
}

// explainSelected is the e key. It reports whether the key was used: a screen
// with no statement to explain (tables, locks, rules ...) leaves it to the
// view underneath, where the Rules view's e means edit.
//
// It runs on the UI goroutine. The plan is fetched by the page itself in the
// background, so nothing here blocks or touches the database.
func (a *App) explainSelected() bool {
	if !a.explainOn() || a.activeView == explainPage {
		return false
	}
	src, ok := a.explainSource()
	if !ok {
		return false
	}
	target, err := src.ExplainTarget()
	if err != nil {
		a.flashStatus(err.Error(), flashWarn)
		return true
	}
	a.guardExplain(target)
	return true
}

func (a *App) explainOn() bool { return a.explainer != nil && !a.explainDisabled }

// guardExplain asks whether tusk's role is privileged before anything is
// planned, because planning can run arbitrary code with that role's rights. A
// role that is not privileged opens the page at once. A privileged one, or one
// that could not be checked, gets a confirmation first, which defaults to
// Cancel and is asked again on every press.
//
// The probe is a round trip, so it runs in a goroutine and the outcome is
// posted to the event loop; if the person has moved on by then nothing opens.
func (a *App) guardExplain(target views.ExplainTarget) {
	from := a.activeView
	ex := a.explainer
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), explainProbeTimeout)
		defer cancel()
		priv, err := ex.ExplainPrivileged(ctx)
		a.post(func() {
			if a.activeView != from {
				return
			}
			if priv || err != nil {
				a.showExplainConfirm(target, err)
				return
			}
			a.showDetail(explainPage, views.NewExplainView(target, ex, a.app, false))
		})
	}()
}

// explainProbeTimeout bounds the privilege check.
const explainProbeTimeout = 5 * time.Second

// explainConfirmPage is the confirmation's page name.
const explainConfirmPage = "explain-confirm-detail"

// showExplainConfirm is the one-key-per-time confirmation. Cancel is the first
// button, so it has focus, like the rule delete confirmation.
func (a *App) showExplainConfirm(target views.ExplainTarget, probeErr error) {
	modal := tview.NewModal().
		SetText(views.ExplainConfirmText(probeErr)).
		AddButtons([]string{"Cancel", "Explain"}).
		SetDoneFunc(func(_ int, label string) {
			a.popDetail(explainConfirmPage)
			if label == "Explain" {
				a.showDetail(explainPage, views.NewExplainView(target, a.explainer, a.app, true))
			}
		})
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail(explainConfirmPage, modal)
}

// explainSource finds what can name a statement: the active list view, or the
// detail page on top.
func (a *App) explainSource() (views.Explainable, bool) {
	if v, ok := a.viewMap[a.activeView]; ok {
		e, ok := v.(views.Explainable)
		return e, ok
	}
	if _, item := a.pages.GetFrontPage(); item != nil {
		if e, ok := item.(views.Explainable); ok {
			return e, true
		}
	}
	return nil, false
}

// explainHint reports whether the status bar should offer e: on the lists and
// detail pages that carry a statement.
func (a *App) explainHint() bool {
	if !a.explainOn() {
		return false
	}
	switch a.activeView {
	case "queries", "transactions", "slow":
		return true
	}
	for _, p := range []string{"query-detail", "txn-detail", "slow-detail", "violation-query-detail", "violation-txn-detail"} {
		if strings.HasPrefix(a.activeView, p) {
			return true
		}
	}
	return false
}
