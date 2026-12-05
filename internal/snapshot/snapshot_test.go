package snapshot_test

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// fakeSource is safe for concurrent use. Each GetActiveQueries call counts as
// one fetch (the poller reads queries first), and returns the call number as
// the PID so tests can tell snapshots apart.
type fakeSource struct {
	mu       sync.Mutex
	fetches  int
	queryErr error
	txnErr   error
	lockErr  error
}

func (f *fakeSource) GetActiveQueries(context.Context) ([]db.Query, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	if f.queryErr != nil {
		// Partial rows alongside an error must not leak into the snapshot.
		return []db.Query{{ResourceBase: db.ResourceBase{PID: -1}}}, f.queryErr
	}
	return []db.Query{{ResourceBase: db.ResourceBase{PID: f.fetches}}}, nil
}

func (f *fakeSource) GetTransactions(context.Context) ([]db.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.txnErr != nil {
		return nil, f.txnErr
	}
	return []db.Transaction{{ResourceBase: db.ResourceBase{PID: f.fetches}}}, nil
}

func (f *fakeSource) GetLocks(context.Context) ([]db.Lock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lockErr != nil {
		return nil, f.lockErr
	}
	return []db.Lock{{BlockedPID: f.fetches}}, nil
}

func (f *fakeSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeSource) setErrs(q, t, l error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queryErr, f.txnErr, f.lockErr = q, t, l
}

const (
	fast    = 10 * time.Millisecond
	waitFor = 3 * time.Second
)

var _ = Describe("Poller", func() {
	var (
		src    *fakeSource
		cancel context.CancelFunc
		ctx    context.Context
		done   chan struct{}
	)

	// start runs the poller and registers cleanup that stops it.
	start := func(p *snapshot.Poller) {
		done = make(chan struct{})
		go func() { defer close(done); p.Run(ctx) }()
		DeferCleanup(func() {
			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
		})
	}

	BeforeEach(func() {
		src = &fakeSource{}
		ctx, cancel = context.WithCancel(context.Background())
		DeferCleanup(func() { cancel() })
	})

	It("fetches immediately, before the first interval elapses", func() {
		p := snapshot.NewPoller(src, time.Hour)
		ch, unsub := p.Subscribe()
		defer unsub()
		start(p)

		var snap snapshot.Snapshot
		Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
		Expect(snap.Queries).To(HaveLen(1))
		Expect(snap.Transactions).To(HaveLen(1))
		Expect(snap.Locks).To(HaveLen(1))
		Expect(snap.At).NotTo(BeZero())
		Expect(snap.Err()).NotTo(HaveOccurred())

		latest, ok := p.Latest()
		Expect(ok).To(BeTrue())
		Expect(latest.Queries).To(Equal(snap.Queries))
	})

	It("reports no latest snapshot before the first fetch", func() {
		_, ok := snapshot.NewPoller(src, time.Hour).Latest()
		Expect(ok).To(BeFalse())
	})

	It("keeps polling on the interval", func() {
		p := snapshot.NewPoller(src, fast)
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 4))
	})

	It("delivers the existing snapshot to a late subscriber", func() {
		p := snapshot.NewPoller(src, time.Hour)
		start(p)
		Eventually(func() bool { _, ok := p.Latest(); return ok }).WithTimeout(waitFor).Should(BeTrue())

		ch, unsub := p.Subscribe()
		defer unsub()
		Expect(ch).To(Receive())
	})

	It("is latest-wins for a slow subscriber and never blocks the poller", func() {
		p := snapshot.NewPoller(src, fast)
		slow, unsubSlow := p.Subscribe()
		defer unsubSlow()
		start(p)

		// The subscriber reads nothing while the poller completes many fetches;
		// the poller must not stall on the full channel.
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 10))

		// Pause so the buffered snapshot is stable, then check it is recent
		// rather than the first one that was produced.
		p.SetPaused(true)
		time.Sleep(3 * fast)
		var snap snapshot.Snapshot
		Expect(slow).To(Receive(&snap))
		Expect(snap.Queries[0].PID).To(BeNumerically(">", 1))
		Expect(slow).NotTo(Receive(), "only one snapshot is buffered")
	})

	It("isolates errors per resource", func() {
		src.setErrs(errors.New("q down"), nil, nil)
		p := snapshot.NewPoller(src, time.Hour)
		ch, unsub := p.Subscribe()
		defer unsub()
		start(p)

		var snap snapshot.Snapshot
		Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
		Expect(snap.QueriesErr).To(MatchError("q down"))
		Expect(snap.Queries).To(BeNil(), "a failed fetch must be nil, not partial or empty")
		Expect(snap.TransactionsErr).NotTo(HaveOccurred())
		Expect(snap.Transactions).To(HaveLen(1))
		Expect(snap.LocksErr).NotTo(HaveOccurred())
		Expect(snap.Locks).To(HaveLen(1))
		Expect(snap.Err()).To(MatchError(ContainSubstring("queries: q down")))
	})

	It("joins every failing resource in Err", func() {
		src.setErrs(errors.New("a"), errors.New("b"), errors.New("c"))
		p := snapshot.NewPoller(src, time.Hour)
		ch, unsub := p.Subscribe()
		defer unsub()
		start(p)

		var snap snapshot.Snapshot
		Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
		Expect(snap.Transactions).To(BeNil())
		Expect(snap.Locks).To(BeNil())
		err := snap.Err()
		Expect(err).To(MatchError(ContainSubstring("transactions: b")))
		Expect(err).To(MatchError(ContainSubstring("locks: c")))
	})

	It("recovers on the next snapshot after a failure", func() {
		src.setErrs(errors.New("blip"), nil, nil)
		p := snapshot.NewPoller(src, fast)
		start(p)
		Eventually(func() error { s, _ := p.Latest(); return s.QueriesErr }).WithTimeout(waitFor).Should(HaveOccurred())

		src.setErrs(nil, nil, nil)
		Eventually(func() error { s, _ := p.Latest(); return s.Err() }).WithTimeout(waitFor).Should(Succeed())
	})

	It("skips ticks while paused", func() {
		p := snapshot.NewPoller(src, fast)
		p.SetPaused(true)
		Expect(p.Paused()).To(BeTrue())
		start(p)

		Eventually(src.count).WithTimeout(waitFor).Should(Equal(1)) // initial fetch only
		Consistently(src.count, 20*fast, fast).Should(Equal(1))

		p.SetPaused(false)
		Expect(p.Paused()).To(BeFalse())
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">", 1))
	})

	It("honors Refresh while paused", func() {
		p := snapshot.NewPoller(src, time.Hour)
		p.SetPaused(true)
		ch, unsub := p.Subscribe()
		defer unsub()
		start(p)
		Eventually(ch).WithTimeout(waitFor).Should(Receive())

		p.Refresh()
		var snap snapshot.Snapshot
		Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
		Expect(snap.Queries[0].PID).To(Equal(2))
	})

	It("coalesces repeated Refresh calls without blocking", func() {
		p := snapshot.NewPoller(src, time.Hour)
		// Not running: Refresh must not block even when nobody is draining.
		for i := 0; i < 100; i++ {
			p.Refresh()
		}
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(Equal(2)) // initial + one coalesced refresh
		Consistently(src.count, 10*fast, fast).Should(Equal(2))
	})

	It("applies SetInterval to a running poller", func() {
		p := snapshot.NewPoller(src, time.Hour)
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(Equal(1))

		p.SetInterval(fast)
		Expect(p.Interval()).To(Equal(fast))
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 3))

		p.SetInterval(0) // ignored
		Expect(p.Interval()).To(Equal(fast))
	})

	It("unsubscribes idempotently and stops delivering", func() {
		p := snapshot.NewPoller(src, fast)
		ch, unsub := p.Subscribe()
		start(p)
		Eventually(ch).WithTimeout(waitFor).Should(Receive())

		unsub()
		Expect(func() { unsub() }).NotTo(Panic())

		// The channel is closed (after draining anything buffered).
		Eventually(ch).WithTimeout(waitFor).Should(BeClosed())
		before := src.count()
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">", before)) // poller unaffected
	})

	It("supports many subscribers independently", func() {
		p := snapshot.NewPoller(src, fast)
		a, unsubA := p.Subscribe()
		b, unsubB := p.Subscribe()
		defer unsubB()
		start(p)

		Eventually(a).WithTimeout(waitFor).Should(Receive())
		unsubA()
		Eventually(b).WithTimeout(waitFor).Should(Receive())
		Eventually(b).WithTimeout(waitFor).Should(Receive())
	})

	It("exits Run when the context is canceled", func() {
		p := snapshot.NewPoller(src, fast)
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 1))

		cancel()
		Eventually(done).WithTimeout(waitFor).Should(BeClosed())
	})

	It("does not publish a snapshot when the context is already canceled", func() {
		p := snapshot.NewPoller(src, time.Hour)
		cancel()
		start(p)
		Eventually(done).WithTimeout(waitFor).Should(BeClosed())
		_, ok := p.Latest()
		Expect(ok).To(BeFalse())
		Expect(src.count()).To(BeZero())
	})
})
