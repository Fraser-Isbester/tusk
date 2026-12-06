// Package refreshtest provides a Refresher whose timers are fired by hand, so
// specs can exercise pause, resume and tick behavior without sleeping.
package refreshtest

import (
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/tui/refresh"
)

// Timers records the timers a Refresher creates and fires them on demand.
type Timers struct {
	mu      sync.Mutex
	periods []time.Duration
	chans   []chan time.Time
}

// New returns a Refresher with the given interval and the Timers driving it.
func New(interval time.Duration) (*refresh.Refresher, *Timers) {
	t := &Timers{}
	return refresh.NewWithTimer(interval, t.timer), t
}

func (t *Timers) timer(d time.Duration) (<-chan time.Time, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan time.Time)
	t.periods = append(t.periods, d)
	t.chans = append(t.chans, ch)
	return ch, func() {}
}

// Count is the number of timers created so far (one per ticker).
func (t *Timers) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.chans)
}

// Period is the period timer i was created with.
func (t *Timers) Period(i int) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.periods[i]
}

// Fire delivers one timer tick to ticker i and returns once the ticker has
// received it.
func (t *Timers) Fire(i int) {
	t.chanAt(i) <- time.Now()
}

// FirePaused ticks timer i and returns only after the tick has been fully
// handled. It sends two ticks (the channel is unbuffered, so the second is
// accepted only after the first was processed), which makes it suitable only
// while the Refresher is paused, when both are dropped.
func (t *Timers) FirePaused(i int) {
	ch := t.chanAt(i)
	ch <- time.Now()
	ch <- time.Now()
}

func (t *Timers) chanAt(i int) chan time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.chans[i]
}
