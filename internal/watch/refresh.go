package watch

// This file owns the TUI's notion of "how often" and "is it paused". Every
// periodic fetch in the TUI takes its cadence from a Refresher instead of
// constructing its own time.Ticker, so a single pause toggle, interval setting
// and one-shot refresh reach all of them.

import (
	"sync"
	"time"
)

// Clock is what views depend on. *Refresher implements it; tests substitute a
// manual one.
type Clock interface {
	// NewTicker returns a ticker that fires every max(floor, interval) while
	// not paused. A floor of 0 means "every interval"; slow views pass their
	// own cadence so they never run faster than the configured interval. The
	// ticker also fires once on a one-shot refresh and on resume.
	NewTicker(floor time.Duration) *Ticker
	// Paused reports whether periodic fetching is paused.
	Paused() bool
}

// Ticker delivers refresh ticks on C. Sends never block: a tick that the
// consumer has not yet taken absorbs later ones.
type Ticker struct {
	C    <-chan struct{}
	stop func()
}

// NewTicker wraps c as a Ticker; stop (may be nil) runs once on Stop.
func NewTicker(c <-chan struct{}, stop func()) *Ticker {
	if stop == nil {
		stop = func() {}
	}
	return &Ticker{C: c, stop: sync.OnceFunc(stop)}
}

// Stop releases the ticker. It is idempotent and safe on a nil Ticker.
func (t *Ticker) Stop() {
	if t != nil {
		t.stop()
	}
}

// timerFunc starts a periodic timer, returning its channel and a stop func.
type timerFunc func(d time.Duration) (<-chan time.Time, func())

func realTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Refresher is the shared pause/interval source.
type Refresher struct {
	interval time.Duration
	now      func() time.Time
	newTimer timerFunc

	mu      sync.Mutex
	paused  bool
	asOf    time.Time // when the frozen data was last updated; valid while paused
	kicks   map[*kick]struct{}
	onFetch []func()
}

type kick struct{ ch chan struct{} }

// New returns a Refresher with the given base interval.
func NewRefresher(interval time.Duration) *Refresher {
	return &Refresher{
		interval: interval,
		now:      time.Now,
		newTimer: realTimer,
		kicks:    make(map[*kick]struct{}),
	}
}

// NewWithTimer is New with the periodic timer source replaced, so tests can
// fire ticks by hand. See the watchtest package.
func NewRefresherWithTimer(interval time.Duration, timer func(d time.Duration) (<-chan time.Time, func())) *Refresher {
	r := NewRefresher(interval)
	r.newTimer = timer
	return r
}

var _ Clock = (*Refresher)(nil)

// Interval returns the base refresh interval.
func (r *Refresher) Interval() time.Duration { return r.interval }

// Paused reports whether periodic fetching is paused.
func (r *Refresher) Paused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

// Staleness reports how long the displayed data has been frozen, and whether
// the Refresher is paused at all. A one-shot Refresh while paused restarts it.
func (r *Refresher) Staleness() (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.paused {
		return 0, false
	}
	return r.now().Sub(r.asOf), true
}

// SetPaused pauses or resumes periodic fetching. Resuming refreshes at once.
func (r *Refresher) SetPaused(paused bool) {
	r.mu.Lock()
	was := r.paused
	r.paused = paused
	if paused && !was {
		r.asOf = r.now()
	}
	r.mu.Unlock()
	if was && !paused {
		r.fire()
	}
}

// Toggle flips the pause state and returns the new one.
func (r *Refresher) Toggle() bool {
	r.mu.Lock()
	next := !r.paused
	r.mu.Unlock()
	r.SetPaused(next)
	return next
}

// Refresh forces one fetch everywhere, even while paused.
func (r *Refresher) Refresh() {
	r.mu.Lock()
	if r.paused {
		r.asOf = r.now()
	}
	r.mu.Unlock()
	r.fire()
}

// OnRefresh registers fn to run on every one-shot Refresh and on resume. It
// is how event-driven sources (the snapshot feed) join the same toggle.
func (r *Refresher) OnRefresh(fn func()) {
	r.mu.Lock()
	r.onFetch = append(r.onFetch, fn)
	r.mu.Unlock()
}

func (r *Refresher) fire() {
	r.mu.Lock()
	ks := make([]*kick, 0, len(r.kicks))
	for k := range r.kicks {
		ks = append(ks, k)
	}
	hooks := append([]func(){}, r.onFetch...)
	r.mu.Unlock()

	for _, k := range ks {
		select {
		case k.ch <- struct{}{}:
		default:
		}
	}
	// Hooks run unlocked: they call into the snapshot poller.
	for _, h := range hooks {
		h()
	}
}

// NewTicker implements Clock.
func (r *Refresher) NewTicker(floor time.Duration) *Ticker {
	period := max(floor, r.interval)
	out := make(chan struct{}, 1)
	k := &kick{ch: make(chan struct{}, 1)}
	done := make(chan struct{})

	r.mu.Lock()
	r.kicks[k] = struct{}{}
	r.mu.Unlock()

	ticks, stopTimer := r.newTimer(period)
	send := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	go func() {
		defer stopTimer()
		for {
			select {
			case <-ticks:
				if !r.Paused() {
					send()
				}
			case <-k.ch:
				send()
			case <-done:
				return
			}
		}
	}()

	return NewTicker(out, func() {
		close(done)
		r.mu.Lock()
		delete(r.kicks, k)
		r.mu.Unlock()
	})
}
