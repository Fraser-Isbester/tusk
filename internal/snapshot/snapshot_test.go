package snapshot_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// fakeSource is safe for concurrent use: the poller fetches the three
// resources from separate goroutines. Each GetActiveQueries call counts as one
// fetch and returns the call number as the PID so tests can tell snapshots
// apart. Delays respect the context, like a real driver.
type fakeSource struct {
	mu                        sync.Mutex
	fetches                   int
	queryErr, txnErr, lockErr error
	qDelay, tDelay, lDelay    time.Duration
	inflightQ, maxInflightQ   int
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeSource) GetActiveQueries(ctx context.Context) ([]db.Query, error) {
	f.mu.Lock()
	f.fetches++
	n := f.fetches
	f.inflightQ++
	f.maxInflightQ = max(f.maxInflightQ, f.inflightQ)
	delay, qerr := f.qDelay, f.queryErr
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflightQ--
		f.mu.Unlock()
	}()

	if err := sleepCtx(ctx, delay); err != nil {
		return nil, err
	}
	if qerr != nil {
		// Partial rows alongside an error must not leak into the snapshot.
		return []db.Query{{ResourceBase: db.ResourceBase{PID: -1}}}, qerr
	}
	return []db.Query{{ResourceBase: db.ResourceBase{PID: n}}}, nil
}

func (f *fakeSource) GetTransactions(ctx context.Context) ([]db.Transaction, error) {
	f.mu.Lock()
	delay, err := f.tDelay, f.txnErr
	f.mu.Unlock()
	if e := sleepCtx(ctx, delay); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return []db.Transaction{{ResourceBase: db.ResourceBase{PID: 1}}}, nil
}

func (f *fakeSource) GetLocks(ctx context.Context) ([]db.Lock, error) {
	f.mu.Lock()
	delay, err := f.lDelay, f.lockErr
	f.mu.Unlock()
	if e := sleepCtx(ctx, delay); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return []db.Lock{{BlockedPID: 1}}, nil
}

// latestPID is the PID of the newest published snapshot's query (0 if none).
func latestPID(p *snapshot.Poller) int {
	s, ok := p.Latest()
	if !ok || len(s.Queries) == 0 {
		return 0
	}
	return s.Queries[0].PID
}

func (f *fakeSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeSource) inflight() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inflightQ
}

func (f *fakeSource) maxInflight() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxInflightQ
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

	It("reports each resource's outcome to the health reporter, and recovery", func() {
		tracker := health.NewTracker()
		p := snapshot.NewPoller(src, time.Hour, snapshot.WithHealth(tracker))
		ch, unsub := p.Subscribe()
		defer unsub()
		src.setErrs(nil, nil, io.ErrUnexpectedEOF)
		start(p)

		Eventually(ch).WithTimeout(waitFor).Should(Receive())
		st := tracker.Status()
		Expect(st.State).To(Equal(health.Degraded))
		Expect(st.Failures).To(HaveLen(1))
		Expect(st.Failures[0].Source).To(Equal("locks"))
		Expect(st.Sources).To(Equal(3))

		src.setErrs(io.EOF, io.EOF, io.EOF)
		p.Refresh()
		Eventually(ch).WithTimeout(waitFor).Should(Receive())
		Expect(tracker.Status().State).To(Equal(health.Disconnected))

		src.setErrs(nil, nil, nil)
		p.Refresh()
		Eventually(ch).WithTimeout(waitFor).Should(Receive())
		Expect(tracker.Status().State).To(Equal(health.Healthy))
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
		// Paused with a long interval so only explicit Refresh calls fetch:
		// every publish is then under the test's control, with no timing.
		p := snapshot.NewPoller(src, time.Hour)
		p.SetPaused(true)
		slow, unsub := p.Subscribe()
		defer unsub()
		start(p)

		const refreshes = 8
		for n := 2; n <= refreshes+1; n++ {
			Eventually(func() int { return latestPID(p) }).WithTimeout(waitFor).Should(Equal(n - 1))
			p.Refresh()
		}
		Eventually(func() int { return latestPID(p) }).WithTimeout(waitFor).Should(Equal(refreshes + 1))

		// The subscriber never read: it holds exactly the newest snapshot.
		var snap snapshot.Snapshot
		Expect(slow).To(Receive(&snap))
		Expect(snap.Queries[0].PID).To(Equal(refreshes + 1))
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

	Describe("fetch timeouts", func() {
		It("gives each resource its own deadline, fetching concurrently", func() {
			// Sequential fetching would take 250ms and blow the 200ms budget
			// for the later resources; each fetch must get its own timeout.
			src.qDelay, src.tDelay, src.lDelay = 120*time.Millisecond, 80*time.Millisecond, 50*time.Millisecond
			p := snapshot.NewPoller(src, time.Hour, snapshot.WithFetchTimeout(200*time.Millisecond))
			ch, unsub := p.Subscribe()
			defer unsub()
			start(p)

			var snap snapshot.Snapshot
			Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
			Expect(snap.Err()).NotTo(HaveOccurred())
			Expect(snap.Queries).To(HaveLen(1))
			Expect(snap.Transactions).To(HaveLen(1))
			Expect(snap.Locks).To(HaveLen(1))
		})

		It("fails only the resource that exceeds its timeout", func() {
			src.tDelay = time.Hour
			p := snapshot.NewPoller(src, time.Hour, snapshot.WithFetchTimeout(50*time.Millisecond))
			ch, unsub := p.Subscribe()
			defer unsub()
			start(p)

			var snap snapshot.Snapshot
			Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
			Expect(snap.TransactionsErr).To(MatchError(context.DeadlineExceeded))
			Expect(snap.Transactions).To(BeNil())
			Expect(snap.QueriesErr).NotTo(HaveOccurred())
			Expect(snap.Queries).To(HaveLen(1))
			Expect(snap.LocksErr).NotTo(HaveOccurred())
			Expect(snap.Locks).To(HaveLen(1))
		})

		It("does not derive the timeout from the interval", func() {
			src.qDelay = 60 * time.Millisecond
			p := snapshot.NewPoller(src, time.Hour, snapshot.WithFetchTimeout(300*time.Millisecond))
			ch, unsub := p.Subscribe()
			defer unsub()
			start(p)
			Eventually(ch).WithTimeout(waitFor).Should(Receive())

			// An interval far shorter than the fetch must not shrink its budget.
			p.SetInterval(fast)
			for i := 0; i < 3; i++ {
				var snap snapshot.Snapshot
				Eventually(ch).WithTimeout(waitFor).Should(Receive(&snap))
				Expect(snap.Err()).NotTo(HaveOccurred())
			}
		})
	})

	It("does not overlap or double-fetch when a fetch is slower than the interval", func() {
		src.qDelay = 60 * time.Millisecond
		p := snapshot.NewPoller(src, fast)
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 4))
		Expect(src.maxInflight()).To(Equal(1))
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

	It("fetches immediately when resumed, not after a full interval", func() {
		p := snapshot.NewPoller(src, time.Hour)
		p.SetPaused(true)
		start(p)
		Eventually(src.count).WithTimeout(waitFor).Should(Equal(1))

		p.SetPaused(false)
		Eventually(src.count).WithTimeout(waitFor).Should(Equal(2))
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

	Describe("lifecycle", func() {
		It("exits Run when the context is canceled", func() {
			p := snapshot.NewPoller(src, fast)
			start(p)
			Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 1))

			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
		})

		It("closes subscriber channels when Run exits", func() {
			p := snapshot.NewPoller(src, time.Hour)
			ch, unsub := p.Subscribe()
			start(p)
			Eventually(ch).WithTimeout(waitFor).Should(Receive())

			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
			Expect(ch).To(BeClosed())
			Expect(func() { unsub() }).NotTo(Panic(), "cancel after Run exit is a no-op")
		})

		It("returns an already-closed channel from Subscribe after Run exited", func() {
			p := snapshot.NewPoller(src, time.Hour)
			start(p)
			Eventually(src.count).WithTimeout(waitFor).Should(Equal(1))
			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())

			ch, unsub := p.Subscribe()
			Expect(ch).To(BeClosed())
			Expect(func() { unsub(); unsub() }).NotTo(Panic())
		})

		It("does not start a second loop when Run is called twice", func() {
			p := snapshot.NewPoller(src, time.Hour)
			start(p)
			Eventually(src.count).WithTimeout(waitFor).Should(Equal(1))

			second := make(chan struct{})
			go func() { defer close(second); p.Run(ctx) }()
			Eventually(second).WithTimeout(waitFor).Should(BeClosed())
			Consistently(src.count, 5*fast, fast).Should(Equal(1))
			Expect(done).NotTo(BeClosed(), "the first loop is still running")
		})

		It("publishes nothing when canceled during an in-flight fetch", func() {
			src.qDelay = time.Hour
			p := snapshot.NewPoller(src, time.Hour)
			ch, unsub := p.Subscribe()
			defer unsub()
			start(p)
			Eventually(src.inflight).WithTimeout(waitFor).Should(Equal(1))

			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
			_, ok := p.Latest()
			Expect(ok).To(BeFalse())
			Expect(ch).To(BeClosed(), "closed without ever carrying a snapshot")
		})

		It("does not fetch when the context is already canceled", func() {
			p := snapshot.NewPoller(src, time.Hour)
			cancel()
			start(p)
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
			_, ok := p.Latest()
			Expect(ok).To(BeFalse())
			Expect(src.count()).To(BeZero())
		})

		It("survives concurrent subscribe, unsubscribe, refresh, pause and interval churn", func() {
			p := snapshot.NewPoller(src, time.Millisecond)
			start(p)

			var (
				wg     sync.WaitGroup
				stop   = make(chan struct{})
				mu     sync.Mutex
				leaked []<-chan snapshot.Snapshot
			)
			for g := 0; g < 16; g++ {
				wg.Add(1)
				go func() {
					defer GinkgoRecover()
					defer wg.Done()
					for n := 0; ; n++ {
						select {
						case <-stop:
							return
						default:
						}
						ch, unsub := p.Subscribe()
						select {
						case <-ch:
						case <-time.After(3 * time.Millisecond):
						}
						if n%7 == 0 {
							// Never unsubscribed: must be closed by Run's exit.
							mu.Lock()
							leaked = append(leaked, ch)
							mu.Unlock()
						} else {
							var inner sync.WaitGroup
							for k := 0; k < 2; k++ {
								inner.Add(1)
								go func() { defer inner.Done(); unsub() }()
							}
							inner.Wait()
						}
						p.Refresh()
						p.SetInterval(time.Duration(1+n%3) * time.Millisecond)
						p.SetPaused(n%4 == 0)
					}
				}()
			}

			Eventually(src.count).WithTimeout(waitFor).Should(BeNumerically(">=", 50))
			close(stop)
			wg.Wait()

			cancel()
			Eventually(done).WithTimeout(waitFor).Should(BeClosed())
			mu.Lock()
			defer mu.Unlock()
			Expect(leaked).NotTo(BeEmpty())
			for _, ch := range leaked {
				Eventually(ch).WithTimeout(waitFor).Should(BeClosed())
			}
		})
	})
})
