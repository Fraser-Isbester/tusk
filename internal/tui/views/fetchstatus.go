package views

import (
	"context"
	"time"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// fetchStatus records whether the rows a view holds came from its latest
// fetch. A view embeds one, guards it with its own mutex, calls succeeded or
// failed after every fetch and decorate on every render. The zero value is a
// view that has not fetched yet.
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

// stale reports whether the rows on screen are older than the latest fetch.
func (f *fetchStatus) stale() bool { return f.err != nil && f.loaded() }

// problem is the failure worded for display, or the zero Problem.
func (f *fetchStatus) problem() health.Problem { return health.Classify(f.err) }

const (
	staleTag = "[#FF5F5F::b] STALE [-::-]"
	errorTag = "[#FF5F5F::b] ERROR [-::-]"
)

// decorate puts the failure on t's border: a single-line title naming the
// problem (and, for stale rows, when they were last good) and a red border.
// A healthy view gets its plain title and border back, which is how recovery
// clears the marks.
func (f *fetchStatus) decorate(t *tview.Table) {
	t.SetTitleAlign(tview.AlignLeft)
	if f.err == nil {
		t.SetTitle("")
		t.SetBorderColor(theme.ColorBorder)
		return
	}
	title := errorTag + " " + f.problem().Message + " "
	if f.stale() {
		title = staleTag + " last good " + f.lastGood.Format("15:04:05") + " [#FF5F5F]" + f.problem().Message + "[-] "
	}
	t.SetTitle(title)
	t.SetBorderColor(theme.ColorRed)
}

// placeholder fills the first body row with the error when a fetch failed
// before any ever succeeded, so the table is not just a header over nothing.
// It reports whether it did.
func (f *fetchStatus) placeholder(t *tview.Table) bool {
	if f.err == nil || f.loaded() {
		return false
	}
	t.SetCell(1, 0, tview.NewTableCell("Cannot load: "+f.problem().Message).
		SetTextColor(theme.ColorRed).
		SetSelectable(false).
		SetExpansion(1))
	return true
}

// fetchWithTimeout bounds a view's own fetch the same way the snapshot poller
// bounds its fetches, so a dead network ends in an error rather than a hang.
func fetchWithTimeout[T any](fetch func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), snapshot.DefaultFetchTimeout)
	defer cancel()
	return fetch(ctx)
}
