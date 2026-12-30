package view

import (
	"context"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/model"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/ui"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Browser shows one resource as a table. It binds the layers under it: a
// model.Table holds the rows and the loop that reads them, a render.Renderer
// turns them into cells, and a ui.Table paints them and keeps the cursor.
//
// A resource's view embeds a Browser and adds only what is its own: its keys,
// its typed accessors, what its rows copy and explain. Everything a list view
// does the same way as every other one lives here.
type Browser[T any] struct {
	// table is the primitive on the page and the one with focus: tbl's own
	// tview.Table, under the name specs drive it by.
	table *tview.Table
	tbl   *ui.Table
	model *model.Table[T]

	// fetch is where a polled browser's rows come from. The model reads it on
	// every fetch, so SetFetch (and specs) can replace it.
	fetch func(context.Context) ([]T, error)

	// renderer builds the renderer for one paint. Whatever a row shows beyond
	// the resource itself (this tick's violations, the user filter) is read
	// here, on the UI goroutine, with mu held.
	renderer func() render.Renderer[T]
	// notes, when set, returns what to show in the body instead of rows.
	notes func(NoteContext) []model1.Note
	// match, when set, replaces the usual filter syntax; see model.Options.
	match func(filter string) func(row *model1.Row) bool

	mu         sync.Mutex
	filterText string
	sortCol    string
	sortAsc    bool
	shown      []T // the rows drawn, in order, after filtering
}

// NoteContext is what a browser's notes are decided from.
type NoteContext struct {
	Status model1.Status
	Filter string
	Rows   int // rows that passed the filter
}

func newBrowser[T any](restore ui.Restore, renderer func() render.Renderer[T]) *Browser[T] {
	tbl := ui.NewTable(restore)
	return &Browser[T]{table: tbl.Table, tbl: tbl, renderer: renderer}
}

// newPolledBrowser returns a browser that lists its own rows every
// max(every, the refresh interval) and reports the outcome to the health
// tracker under source.
func newPolledBrowser[T any](l dao.Lister[T], clock watch.Clock, every time.Duration, source string, restore ui.Restore, renderer func() render.Renderer[T]) *Browser[T] {
	b := newBrowser(restore, renderer)
	b.fetch = l.List
	b.model = model.NewPolled[T](dao.ListFunc[T](func(ctx context.Context) ([]T, error) { return b.fetch(ctx) }), clock, every, source)
	return b
}

// newFedBrowser returns a browser whose rows come out of the shared activity
// snapshots.
func newFedBrowser[T any](f dao.Folder[T], feed watch.Feed, restore ui.Restore, renderer func() render.Renderer[T]) *Browser[T] {
	b := newBrowser(restore, renderer)
	b.model = model.NewFed(f, feed)
	return b
}

// newLiveBrowser returns a browser over state that is already in memory: it
// repaints every refresh interval and reads its rows as it paints.
func newLiveBrowser[T any](l dao.Lister[T], clock watch.Clock, restore ui.Restore, renderer func() render.Renderer[T]) *Browser[T] {
	b := newBrowser(restore, renderer)
	b.model = model.NewLive(l, clock)
	return b
}

// Table returns the underlying tview.Table.
func (b *Browser[T]) Table() *tview.Table { return b.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (b *Browser[T]) SetHealth(r health.Reporter) { b.model.SetHealth(r) }

// ItemCount returns the number of rows last read, whatever the filter hides.
func (b *Browser[T]) ItemCount() int { return b.model.Count() }

// Start begins keeping the rows current and repainting as they change.
func (b *Browser[T]) Start(app UI) {
	b.model.Watch(func() { app.QueueUpdateDraw(func() { b.render() }) })
}

// Stop ends what Start began. It never waits.
func (b *Browser[T]) Stop() { b.model.Stop() }

// SetFilter sets the filter text and repaints.
func (b *Browser[T]) SetFilter(text string) {
	b.mu.Lock()
	b.filterText = text
	b.mu.Unlock()
	b.render()
}

// SetFetch replaces the row source, for specs that run the view without a
// database. Call it before Start.
func (b *Browser[T]) SetFetch(f func(context.Context) ([]T, error)) { b.fetch = f }

// Load replaces the rows as a successful fetch would and redraws. It lets a
// caller that already holds the rows (and the specs) fill the view without a
// database; call it on the UI goroutine.
func (b *Browser[T]) Load(rows []T) {
	b.model.Load(rows)
	b.render()
}

// Selected returns the resource on the row under the cursor: the row as
// drawn, whatever has been fetched since.
func (b *Browser[T]) Selected() (T, bool) {
	row, _ := b.table.GetSelection()
	b.mu.Lock()
	defer b.mu.Unlock()
	if idx := row - 1; idx >= 0 && idx < len(b.shown) {
		return b.shown[idx], true
	}
	var none T
	return none, false
}

// refresh fetches once, now, as a tick of a polled browser does.
func (b *Browser[T]) refresh() { b.model.Refresh() }

// update folds one snapshot in, as a fed browser does for each it receives.
func (b *Browser[T]) update(snap watch.Snapshot) { b.model.Fold(snap) }

// refreshSoon asks the poller for a fresh snapshot; the browser redraws when
// it arrives.
func (b *Browser[T]) refreshSoon() {
	if f := b.model.Feed(); f != nil {
		f.Refresh()
	}
}

// render repaints the table from the model. It runs on the UI goroutine.
func (b *Browser[T]) render() {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, shown := b.model.Peek(model.Options[T]{
		Renderer: b.renderer(),
		Filter:   b.filterText,
		Match:    b.match,
		Sort:     model1.SortColumn{Name: b.sortCol, Asc: b.sortAsc},
	})
	if b.notes != nil {
		data.Notes = b.notes(NoteContext{Status: data.Status, Filter: b.filterText, Rows: len(data.Rows)})
	}
	b.shown = shown
	b.tbl.Update(data)
}

// toggleSort orders the table by col, or flips the order when it already is.
func (b *Browser[T]) toggleSort(col string) {
	b.mu.Lock()
	if b.sortCol == col {
		b.sortAsc = !b.sortAsc
	} else {
		b.sortCol = col
		b.sortAsc = true
	}
	b.mu.Unlock()
	b.render()
}

// sortKey handles Shift+letter for the columns a browser sorts by, and
// reports whether it took the key.
func (b *Browser[T]) sortKey(event *tcell.EventKey, columns map[rune]string) bool {
	if event.Modifiers()&tcell.ModShift == 0 || event.Key() != tcell.KeyRune {
		return false
	}
	col, ok := columns[event.Rune()]
	if !ok {
		return false
	}
	b.toggleSort(col)
	return true
}
