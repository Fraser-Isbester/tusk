// Package model holds what a table shows: the rows a dao last read, whether
// that read worked, and the loop that reads again. A view asks it for
// model1.TableData each time it paints. Nothing here draws.
package model

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Table is the rows of one resource and the state of fetching them.
//
// It gets its rows in one of three ways, chosen by its constructor: it lists
// them itself on a ticker (NewPolled), it takes them out of the shared
// activity snapshots (NewFed), or, over state that is already in memory, it
// lists them each time it is painted (NewLive).
type Table[T any] struct {
	mu      sync.Mutex
	rows    []T
	history []T
	status  model1.Status

	lister dao.Lister[T]
	folder dao.Folder[T]
	feed   watch.Feed
	clock  watch.Clock
	every  time.Duration
	live   bool

	source    string
	health    health.Reporter
	healthErr func(error) error

	// Watch and Stop run on the UI goroutine only, as a view's Start and Stop do.
	ticker *watch.Ticker
	done   chan struct{}
}

// NewPolled returns a table that lists its own rows: once when watched, then
// every max(every, the refresh interval) while not paused. Each outcome is
// reported to the health tracker under source.
func NewPolled[T any](l dao.Lister[T], clock watch.Clock, every time.Duration, source string) *Table[T] {
	return &Table[T]{lister: l, clock: clock, every: every, source: source, health: health.Discard}
}

// NewFed returns a table whose rows come out of the shared activity
// snapshots. The poller that fetched them reports their health.
func NewFed[T any](f dao.Folder[T], feed watch.Feed) *Table[T] {
	return &Table[T]{folder: f, feed: feed, health: health.Discard}
}

// NewLive returns a table over state that is already in memory, such as the
// rules engine's. It has nothing to fetch ahead of time: it asks for a repaint
// on every tick and lists its rows as it is painted, so what is drawn is never
// older than the paint.
func NewLive[T any](l dao.Lister[T], clock watch.Clock) *Table[T] {
	return &Table[T]{lister: l, clock: clock, live: true, health: health.Discard}
}

// SetHealth directs fetch outcomes to r. Call before Watch.
func (t *Table[T]) SetHealth(r health.Reporter) {
	if r != nil {
		t.health = r
	}
}

// MapHealth sets what the health tracker hears for a fetch error, for a
// failure that is not the server's (a missing extension is the view's to
// explain, not a connection problem). Call before Watch.
func (t *Table[T]) MapHealth(f func(error) error) { t.healthErr = f }

// Feed returns the snapshot feed of a fed table, or nil.
func (t *Table[T]) Feed() watch.Feed { return t.feed }

// Watch starts the loop that keeps the rows current. It calls changed after
// every round, failed ones included: a failure changes what the table shows
// too. A second Watch replaces the first.
func (t *Table[T]) Watch(changed func()) {
	t.Stop()
	done := make(chan struct{})
	t.done = done
	if t.folder != nil {
		snaps, unsubscribe := t.feed.Subscribe()
		go func() {
			defer unsubscribe()
			for {
				select {
				case snap, ok := <-snaps:
					if !ok {
						return
					}
					t.Fold(snap)
					changed()
				case <-done:
					return
				}
			}
		}()
		return
	}
	ticker := t.clock.NewTicker(t.every)
	t.ticker = ticker
	go func() {
		t.tick()
		changed()
		for {
			select {
			case <-ticker.C:
				t.tick()
				changed()
			case <-done:
				return
			}
		}
	}()
}

// Stop ends the loop Watch started. It never waits, and stopping a table that
// is not watched does nothing.
func (t *Table[T]) Stop() {
	if t.ticker != nil {
		t.ticker.Stop()
	}
	if t.done != nil {
		close(t.done)
		t.done = nil
	}
}

func (t *Table[T]) tick() {
	if !t.live {
		t.Refresh()
	}
}

// Refresh lists the rows once, now. A failure keeps the rows there were.
func (t *Table[T]) Refresh() {
	if t.lister == nil {
		return
	}
	// Bounded the same way the snapshot poller bounds its fetches, so a dead
	// network ends in an error rather than a hang.
	ctx, cancel := context.WithTimeout(context.Background(), watch.DefaultFetchTimeout)
	rows, err := t.lister.List(ctx)
	cancel()
	if t.source != "" {
		reported := err
		if t.healthErr != nil {
			reported = t.healthErr(err)
		}
		t.health.Report(t.source, reported)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.status.Err = err
		return
	}
	t.rows = rows
	t.status = model1.Status{LastGood: time.Now()}
}

// Fold takes one snapshot's rows. A snapshot whose fetch of this resource
// failed keeps the rows there were.
func (t *Table[T]) Fold(snap watch.Snapshot) {
	if t.folder == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// Under the lock: a dao that tracks ended rows changes its own state here,
	// and Peek reads the slices it hands back.
	rows, history, err := t.folder.Fold(snap)
	if err != nil {
		t.status.Err = err
		return
	}
	t.rows, t.history = rows, history
	at := snap.At
	if at.IsZero() {
		at = time.Now()
	}
	t.status = model1.Status{LastGood: at}
}

// Load replaces the rows as a successful fetch would.
func (t *Table[T]) Load(rows []T) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows = rows
	t.status = model1.Status{LastGood: time.Now()}
}

// SetRows replaces the rows and leaves the fetch status alone.
func (t *Table[T]) SetRows(rows []T) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows = rows
}

// Rows returns the rows last read, in the order they are held. It is the
// table's own slice: do not change it.
func (t *Table[T]) Rows() []T {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rows
}

// SetHistory replaces the ended rows and leaves the fetch status alone.
func (t *Table[T]) SetHistory(rows []T) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.history = rows
}

// History returns the rows that have ended, oldest first.
func (t *Table[T]) History() []T {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.history
}

// Count is the number of rows last read, whatever a filter hides.
func (t *Table[T]) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.rows)
}

// Status says whether the rows came from the latest fetch.
func (t *Table[T]) Status() model1.Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Options is how a table is looked at for one paint: what draws the rows, and
// the filter and order the user chose.
type Options[T any] struct {
	Renderer render.Renderer[T]
	Filter   string
	// Match builds the row test for a filter. Nil is MatchFilter.
	Match func(filter string) func(row *model1.Row) bool
	Sort  model1.SortColumn
}

// Peek renders the rows for one paint. It returns the table data and, row for
// row, the resources behind it, so the view can act on the row under the
// cursor without looking it up again.
//
// Sorting reorders the rows the table holds, not a copy: the order has to
// stay put between paints for the cursor to stay on its row.
func (t *Table[T]) Peek(o Options[T]) (*model1.TableData, []T) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.live {
		t.rows, _ = t.lister.List(context.Background())
	}

	r := o.Renderer
	if s, ok := r.(render.Sorter[T]); ok && o.Sort.Name != "" {
		if less := s.Less(o.Sort.Name); less != nil {
			rows := t.rows
			sort.SliceStable(rows, func(i, j int) bool {
				if !o.Sort.Asc {
					return !less(rows[i], rows[j])
				}
				return less(rows[i], rows[j])
			})
		}
	}

	match := o.Match
	if match == nil {
		match = MatchFilter
	}
	keep := match(o.Filter)

	data := &model1.TableData{Header: r.Header(), Sort: o.Sort, Status: t.status}
	shown := make([]T, 0, len(t.rows)+len(t.history))
	add := func(item T, render func(T, *model1.Row) bool) {
		var row model1.Row
		if !render(item, &row) || !keep(&row) {
			return
		}
		data.Rows = append(data.Rows, row)
		shown = append(shown, item)
	}
	for _, item := range t.rows {
		add(item, r.Render)
	}
	if hr, ok := r.(render.HistoryRenderer[T]); ok {
		for _, item := range t.history {
			add(item, hr.RenderHistory)
		}
	}
	return data, shown
}

// MatchFilter is the default row test: the filter syntax of
// model1.ParseFilter against each row's Match values, or against its cells
// when it has none.
func MatchFilter(filter string) func(row *model1.Row) bool {
	f := model1.ParseFilter(filter)
	return func(row *model1.Row) bool {
		if row.Match != nil || f.Empty() {
			return f.Match(row.Match...)
		}
		texts := make([]string, len(row.Cells))
		for i, c := range row.Cells {
			texts[i] = c.Text
		}
		return f.Match(texts...)
	}
}
