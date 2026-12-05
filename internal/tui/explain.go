package tui

import (
	"strings"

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

// explainSelected is the e key. It reports whether the key was used: a screen
// with no statement to explain (tables, locks, rules ...) leaves it to the
// view underneath, where the Rules view's e means edit.
//
// It runs on the UI goroutine. The plan is fetched by the page itself in the
// background, so nothing here blocks or touches the database.
func (a *App) explainSelected() bool {
	if a.explainer == nil || a.activeView == explainPage {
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
	a.showDetail(explainPage, views.NewExplainView(target, a.explainer, a.app))
	return true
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
	if a.explainer == nil {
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
