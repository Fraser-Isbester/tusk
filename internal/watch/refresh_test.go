package watch

import (
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const waitFor = 2 * time.Second

// fakeTimers replaces real timers: tests fire them by hand. The channels are
// unbuffered, so once a second tick has been accepted the first has been
// fully handled, which makes "nothing was delivered" assertions race-free.
type fakeTimers struct {
	mu      sync.Mutex
	periods []time.Duration
	chans   []chan time.Time
}

func (f *fakeTimers) timer(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time)
	f.periods = append(f.periods, d)
	f.chans = append(f.chans, ch)
	return ch, func() {}
}

// fire sends two ticks. Only the first is guaranteed handled when it returns;
// the second is still in flight. That is fine while paused (both are dropped)
// but while running it can deliver a second tick later, so never assert that a
// running ticker produced exactly one tick.
func (f *fakeTimers) fire(i int) {
	f.mu.Lock()
	ch := f.chans[i]
	f.mu.Unlock()
	ch <- time.Now()
	ch <- time.Now()
}

func (f *fakeTimers) period(i int) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.periods[i]
}

var _ = Describe("Refresher", func() {
	var (
		r     *Refresher
		timer *fakeTimers
		now   time.Time
	)

	BeforeEach(func() {
		timer = &fakeTimers{}
		now = time.Unix(1000, 0)
		r = NewRefresher(2 * time.Second)
		r.newTimer = timer.timer
		r.now = func() time.Time { return now }
	})

	It("ticks at max(floor, interval)", func() {
		fast := r.NewTicker(0)
		slow := r.NewTicker(30 * time.Second)
		below := r.NewTicker(time.Second)
		DeferCleanup(fast.Stop)
		DeferCleanup(slow.Stop)
		DeferCleanup(below.Stop)

		Expect(timer.period(0)).To(Equal(2 * time.Second))
		Expect(timer.period(1)).To(Equal(30 * time.Second))
		Expect(timer.period(2)).To(Equal(2 * time.Second))
	})

	It("never ticks a slow view faster than a long interval", func() {
		r = NewRefresher(time.Minute)
		r.newTimer = timer.timer
		tk := r.NewTicker(30 * time.Second)
		DeferCleanup(tk.Stop)
		Expect(timer.period(0)).To(Equal(time.Minute))
	})

	It("delivers ticks while running", func() {
		tk := r.NewTicker(0)
		DeferCleanup(tk.Stop)
		timer.fire(0)
		Expect(tk.C).To(Receive())
	})

	It("drops ticks while paused", func() {
		tk := r.NewTicker(0)
		DeferCleanup(tk.Stop)
		r.SetPaused(true)
		timer.fire(0)
		Expect(tk.C).NotTo(Receive())
	})

	It("ticks immediately on resume", func() {
		tk := r.NewTicker(0)
		DeferCleanup(tk.Stop)
		r.SetPaused(true)
		r.SetPaused(false)
		Eventually(tk.C).WithTimeout(waitFor).Should(Receive())
	})

	It("does not refresh on a redundant SetPaused(false)", func() {
		// Resume is the only SetPaused path that kicks tickers, and every kick
		// goes through fire, which also runs the refresh hooks. A hook count
		// of zero therefore proves no kick was queued, without waiting on
		// goroutine scheduling to see whether a tick shows up.
		calls := 0
		r.OnRefresh(func() { calls++ })
		tk := r.NewTicker(0)
		DeferCleanup(tk.Stop)

		r.SetPaused(false)
		Expect(calls).To(BeZero())
		for k := range r.kicks {
			Expect(k.ch).To(BeEmpty(), "no kick queued")
		}

		r.SetPaused(true)
		r.SetPaused(true)
		Expect(calls).To(BeZero(), "pausing, even twice, never refreshes")
		r.SetPaused(false)
		Expect(calls).To(Equal(1), "a real resume does")
	})

	It("one-shot Refresh ticks every ticker even while paused", func() {
		a, b := r.NewTicker(0), r.NewTicker(time.Minute)
		DeferCleanup(a.Stop)
		DeferCleanup(b.Stop)
		r.SetPaused(true)
		r.Refresh()
		Eventually(a.C).WithTimeout(waitFor).Should(Receive())
		Eventually(b.C).WithTimeout(waitFor).Should(Receive())
		Expect(r.Paused()).To(BeTrue(), "a one-shot refresh does not resume")
	})

	It("delivers nothing after Stop and tolerates double Stop", func() {
		tk := r.NewTicker(0)
		tk.Stop()
		tk.Stop()
		r.Refresh()
		Expect(r.kicks).To(BeEmpty())
		Expect(tk.C).NotTo(Receive())
		(*Ticker)(nil).Stop()
	})

	It("runs refresh hooks on Refresh and resume, not on pause", func() {
		calls := 0
		r.OnRefresh(func() { calls++ })
		r.SetPaused(true)
		Expect(calls).To(Equal(0))
		r.Refresh()
		Expect(calls).To(Equal(1))
		r.SetPaused(false)
		Expect(calls).To(Equal(2))
	})

	It("Toggle flips and reports the new state", func() {
		Expect(r.Toggle()).To(BeTrue())
		Expect(r.Paused()).To(BeTrue())
		Expect(r.Toggle()).To(BeFalse())
		Expect(r.Paused()).To(BeFalse())
	})

	It("reports staleness since the pause, restarted by a one-shot refresh", func() {
		_, paused := r.Staleness()
		Expect(paused).To(BeFalse())

		r.SetPaused(true)
		now = now.Add(12 * time.Second)
		d, paused := r.Staleness()
		Expect(paused).To(BeTrue())
		Expect(d).To(Equal(12 * time.Second))

		r.Refresh()
		now = now.Add(3 * time.Second)
		d, _ = r.Staleness()
		Expect(d).To(Equal(3 * time.Second))
	})

	It("exposes the interval", func() {
		Expect(r.Interval()).To(Equal(2 * time.Second))
	})
})
