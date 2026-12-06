package tui

import (
	"sync"

	"github.com/rivo/tview"
)

// poster is how every goroutine other than the event loop hands work to it.
// It wraps the tview application and satisfies views.UI.
//
// tview's QueueUpdate does not return until the event loop has run the
// function, so a goroutine that calls it after (or just as) the loop ends
// blocks forever. In a process that is about to exit that is harmless, but it
// is a leak the specs rightly reject, and it would be a real one if the loop
// ever ended before the process.
//
// The fix is ordering, in one place. requestQuit first closes the poster,
// after which a new hand-off is a no-op (the work it carried is about to be
// discarded with the screen), then waits, off the UI goroutine and while the
// loop is still running, for every hand-off already in flight, and only then
// stops the loop. Nothing can be waiting on a loop that no longer runs.
//
// The UI goroutine itself never calls these (it would wait on itself), and it
// never waits for them: only closeAndWait waits, from its own goroutine.
type poster struct {
	app *tview.Application

	mu       sync.Mutex
	closed   bool
	inflight sync.WaitGroup
}

func newPoster(app *tview.Application) *poster { return &poster{app: app} }

// enter registers a hand-off; false once the poster is closed.
func (p *poster) enter() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.inflight.Add(1)
	return true
}

// QueueUpdate runs f on the event loop and returns when it has run, or at
// once, without running f, when the application is quitting.
func (p *poster) QueueUpdate(f func()) *tview.Application {
	if !p.enter() {
		return p.app
	}
	defer p.inflight.Done()
	return p.app.QueueUpdate(f)
}

// QueueUpdateDraw is QueueUpdate followed by a redraw.
func (p *poster) QueueUpdateDraw(f func()) *tview.Application {
	if !p.enter() {
		return p.app
	}
	defer p.inflight.Done()
	return p.app.QueueUpdateDraw(f)
}

// SetFocus and GetFocus pass through: they take tview's own lock, not the
// update queue.
func (p *poster) SetFocus(prim tview.Primitive) *tview.Application { return p.app.SetFocus(prim) }
func (p *poster) GetFocus() tview.Primitive                        { return p.app.GetFocus() }

// close makes every later hand-off a no-op. It never blocks.
func (p *poster) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

// closeAndWait closes the poster and waits for the hand-offs in flight. The
// event loop must still be running, and the caller must not be the UI
// goroutine.
func (p *poster) closeAndWait() {
	p.close()
	p.inflight.Wait()
}
