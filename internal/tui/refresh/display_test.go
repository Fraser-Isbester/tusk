package refresh

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// fakeFeed hands the Display an unbuffered channel, so a send returns only
// once Display.Run has taken it. Sending two snapshots therefore proves the
// first was fully handled, with no sleeps.
type fakeFeed struct {
	ch        chan snapshot.Snapshot
	mu        sync.Mutex
	refreshes int
}

func (f *fakeFeed) Subscribe() (<-chan snapshot.Snapshot, func()) { return f.ch, func() {} }
func (f *fakeFeed) Latest() (snapshot.Snapshot, bool)             { return snapshot.Snapshot{}, false }
func (f *fakeFeed) Refresh() {
	f.mu.Lock()
	f.refreshes++
	f.mu.Unlock()
}
func (f *fakeFeed) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

// send delivers snapshots in order; each send returns once Run has taken it,
// so all but the last are fully handled on return.
func (f *fakeFeed) send(pids ...int) {
	for _, p := range pids {
		f.ch <- snapWith(p)
	}
}

// barrier returns once every snapshot sent so far has been handled.
func (f *fakeFeed) barrier() { f.ch <- snapWith(-1) }

func snapWith(pid int) snapshot.Snapshot {
	return snapshot.Snapshot{Queries: []db.Query{{ResourceBase: db.ResourceBase{PID: pid}}}}
}

var _ = Describe("Display", func() {
	var (
		feed *fakeFeed
		r    *Refresher
		d    *Display
		sub  <-chan snapshot.Snapshot
	)

	latest := func() int {
		s, ok := d.Latest()
		if !ok {
			return 0
		}
		return s.Queries[0].PID
	}

	BeforeEach(func() {
		feed = &fakeFeed{ch: make(chan snapshot.Snapshot)}
		r = New(time.Hour)
		d = NewDisplay(feed, r)
		var cancel func()
		sub, cancel = d.Subscribe()
		DeferCleanup(cancel)

		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); d.Run(ctx) }()
		DeferCleanup(func() { stop(); Eventually(done).WithTimeout(waitFor).Should(BeClosed()) })
	})

	It("relays snapshots while running", func() {
		feed.send(2)
		Eventually(latest).WithTimeout(waitFor).Should(Equal(2))
		var got snapshot.Snapshot
		Eventually(sub).WithTimeout(waitFor).Should(Receive(&got))
		Expect(got.Queries[0].PID).To(Equal(2))
	})

	It("freezes while paused and keeps the last frame", func() {
		feed.send(1)
		Eventually(latest).WithTimeout(waitFor).Should(Equal(1))
		r.SetPaused(true)
		feed.send(2, 3)
		feed.barrier()
		Expect(latest()).To(Equal(1))
	})

	It("a subscriber opened while paused gets the frozen frame", func() {
		feed.send(1)
		Eventually(latest).WithTimeout(waitFor).Should(Equal(1))
		r.SetPaused(true)
		feed.send(5)
		feed.barrier()

		late, cancel := d.Subscribe()
		DeferCleanup(cancel)
		var got snapshot.Snapshot
		Expect(late).To(Receive(&got))
		Expect(got.Queries[0].PID).To(Equal(1))
	})

	It("lets exactly one snapshot through per one-shot refresh while paused", func() {
		feed.send(1)
		Eventually(latest).WithTimeout(waitFor).Should(Equal(1))
		r.SetPaused(true)
		before := feed.count()
		r.Refresh()
		Expect(feed.count()).To(Equal(before+1), "Refresh asks the source to fetch")

		feed.send(2) // consumes the one-shot
		feed.send(3) // dropped
		feed.barrier()
		Expect(latest()).To(Equal(2))
	})

	It("resume asks the source for a fresh fetch and shows frames again", func() {
		r.SetPaused(true)
		before := feed.count()
		r.SetPaused(false)
		Expect(feed.count()).To(Equal(before + 1))
		feed.send(7)
		Eventually(latest).WithTimeout(waitFor).Should(Equal(7))
	})

	It("does not leave a one-shot armed across a resume", func() {
		r.SetPaused(true)
		d.Refresh() // arms the token
		r.SetPaused(false)
		r.SetPaused(true)
		feed.send(30, 31)
		feed.barrier()
		Expect(latest()).To(Equal(0), "nothing was shown after the re-pause")
	})

	It("closes subscribers when Run exits", func() {
		ctx, stop := context.WithCancel(context.Background())
		d2 := NewDisplay(&fakeFeed{ch: make(chan snapshot.Snapshot)}, New(time.Hour))
		ch, cancel := d2.Subscribe()
		DeferCleanup(cancel)
		stop()
		d2.Run(ctx)
		Expect(ch).To(BeClosed())
	})
})
