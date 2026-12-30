package view

import (
	"context"
	"time"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// fetchStatus records whether the rows a view holds came from its latest
// fetch, for the views that fetch for themselves instead of through a
// model.Table. Such a view embeds one, guards it with its own mutex, calls
// succeeded or failed after every fetch and decorate on every render. The zero
// value is a view that has not fetched yet.
//
// A failed fetch never clears rows: the view keeps the last good ones and
// marks them stale, so an outage can not be mistaken for an idle server.
type fetchStatus struct {
	err      error
	lastGood time.Time
}

func (f *fetchStatus) succeeded(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	f.err, f.lastGood = nil, at
}

func (f *fetchStatus) failed(err error) { f.err = err }

// loaded reports whether any fetch has ever succeeded.
func (f *fetchStatus) loaded() bool { return !f.lastGood.IsZero() }

// problem is the failure worded for display, or the zero Problem.
func (f *fetchStatus) problem() health.Problem { return health.Classify(f.err) }

func (f *fetchStatus) status() model1.Status { return model1.Status{Err: f.err, LastGood: f.lastGood} }

// decorate puts the failure on t's border; see ui.Decorate.
func (f *fetchStatus) decorate(t *tview.Table) { ui.Decorate(t, f.status()) }

// placeholder fills the first body row with the error when a fetch failed
// before any ever succeeded, so the table is not just a header over nothing.
func (f *fetchStatus) placeholder(t *tview.Table) {
	if n, ok := ui.Placeholder(f.status()); ok {
		ui.NoteRow(t, n)
	}
}

// fetchWithTimeout bounds a view's own fetch the same way the snapshot poller
// bounds its fetches, so a dead network ends in an error rather than a hang.
func fetchWithTimeout[T any](fetch func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), watch.DefaultFetchTimeout)
	defer cancel()
	return fetch(ctx)
}
