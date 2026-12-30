// Package watch owns the pollers and what they cache. Its Poller is the single
// polling loop that reads pg_stat_activity state (queries, transactions, locks)
// and fans each result out to every consumer: list views, detail views, the
// rules engine and the daemon. Its Refresher (refresh.go) is where "how often"
// and "is it paused" live for everything that polls.
package watch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
)

// DefaultFetchTimeout bounds each resource fetch. It matches the 5s
// statement_timeout the db pool sets on every connection, so the poller never
// gives up on a statement the server would still have let run. It is
// deliberately independent of the polling interval: a fast interval or a
// runtime SetInterval must not turn slow-but-healthy queries into failures.
const DefaultFetchTimeout = 5 * time.Second

// Source is what the poller reads from; *client.DB satisfies it.
type Source interface {
	GetActiveQueries(ctx context.Context) ([]client.Query, error)
	GetTransactions(ctx context.Context) ([]client.Transaction, error)
	GetLocks(ctx context.Context) ([]client.Lock, error)
}

// Snapshot is one tick's view of activity. A resource whose fetch failed has a
// non-nil error and a nil slice; consumers must not treat that as "empty".
// Slices are shared between subscribers and must be treated as read-only.
type Snapshot struct {
	At           time.Time
	Queries      []client.Query
	Transactions []client.Transaction
	Locks        []client.Lock

	QueriesErr, TransactionsErr, LocksErr error

	// FetchDuration is how long the three fetches took, together.
	FetchDuration time.Duration
}

// Err joins the per-resource errors, or returns nil if every fetch succeeded.
func (s Snapshot) Err() error {
	var errs [3]error
	if s.QueriesErr != nil {
		errs[0] = fmt.Errorf("queries: %w", s.QueriesErr)
	}
	if s.TransactionsErr != nil {
		errs[1] = fmt.Errorf("transactions: %w", s.TransactionsErr)
	}
	if s.LocksErr != nil {
		errs[2] = fmt.Errorf("locks: %w", s.LocksErr)
	}
	return errors.Join(errs[:]...)
}

// Option configures a Poller.
type Option func(*Poller)

// WithFetchTimeout sets the per-resource fetch timeout (default
// DefaultFetchTimeout). Non-positive values are ignored.
func WithFetchTimeout(d time.Duration) Option {
	return func(p *Poller) {
		if d > 0 {
			p.fetchTimeout = d
		}
	}
}

// WithHealth makes the poller report the outcome of every resource fetch
// (sources "queries", "transactions" and "locks") to r. Reporting happens in
// the poller, not in its consumers, so it continues while the display is
// paused and does not depend on which views are open.
func WithHealth(r health.Reporter) Option {
	return func(p *Poller) {
		if r != nil {
			p.health = r
		}
	}
}

// Poller fetches snapshots on an interval and publishes them to subscribers.
//
// The tick is re-armed after a fetch completes, so the period is the interval
// plus the fetch time and fetches never overlap. Queries, transactions and
// locks are fetched concurrently, each with its own timeout; one slow
// resource fails alone.
//
// Subscribers must never call back into the UI while holding a lock that the
// UI goroutine may also need: tview's QueueUpdateDraw blocks until the UI
// goroutine runs the update.
//
// A Poller runs once. When Run exits every subscriber channel is closed, and
// later Subscribe calls return an already-closed channel.
type Poller struct {
	src          Source
	fetchTimeout time.Duration
	health       health.Reporter
	started      atomic.Bool

	hub Hub

	mu       sync.Mutex
	interval time.Duration
	paused   bool

	refresh chan struct{} // buffered(1): coalesced out-of-band fetch requests
	wake    chan struct{} // buffered(1): interval changed, re-arm the timer
}

// NewPoller returns a poller that reads src every interval once Run is called.
func NewPoller(src Source, interval time.Duration, opts ...Option) *Poller {
	p := &Poller{
		src:          src,
		fetchTimeout: DefaultFetchTimeout,
		health:       health.Discard,
		interval:     interval,
		refresh:      make(chan struct{}, 1),
		wake:         make(chan struct{}, 1),
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Run blocks until ctx is canceled. It fetches immediately (even if paused, so
// consumers have data to show), then on every interval unless paused. On exit
// it closes every subscriber channel. Only the first call runs; later calls
// return immediately.
func (p *Poller) Run(ctx context.Context) {
	if !p.started.CompareAndSwap(false, true) {
		return
	}
	defer p.hub.Close()

	timer := time.NewTimer(p.Interval())
	defer timer.Stop()

	rearm := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(p.Interval())
	}

	p.fetch(ctx)
	rearm()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if !p.Paused() {
				p.fetch(ctx)
			}
			rearm()
		case <-p.refresh:
			p.fetch(ctx)
			rearm()
		case <-p.wake:
			rearm()
		}
	}
}

// Subscribe returns a channel of snapshots and a func that unsubscribes (and
// closes the channel); see Hub.Subscribe for the delivery guarantees.
func (p *Poller) Subscribe() (<-chan Snapshot, func()) { return p.hub.Subscribe() }

// Latest returns the most recent snapshot, if any fetch has completed.
func (p *Poller) Latest() (Snapshot, bool) { return p.hub.Latest() }

// Refresh requests an immediate out-of-band fetch. It never blocks and
// repeated requests before the fetch starts coalesce into one. It works while
// paused.
func (p *Poller) Refresh() {
	select {
	case p.refresh <- struct{}{}:
	default:
	}
}

// SetPaused pauses or resumes interval ticks. Refresh still fetches. Resuming
// fetches immediately instead of waiting out the rest of the interval.
func (p *Poller) SetPaused(paused bool) {
	p.mu.Lock()
	was := p.paused
	p.paused = paused
	p.mu.Unlock()
	if was && !paused {
		p.Refresh()
	}
}

// Paused reports whether interval ticks are being skipped.
func (p *Poller) Paused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paused
}

// SetInterval changes the polling interval; the running timer is re-armed
// with the new value. Non-positive values are ignored.
func (p *Poller) SetInterval(d time.Duration) {
	if d <= 0 {
		return
	}
	p.mu.Lock()
	p.interval = d
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Interval returns the current polling interval.
func (p *Poller) Interval() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.interval
}

func (p *Poller) fetch(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	snap := Fetch(ctx, p.src, p.fetchTimeout)
	// Shutdown mid-fetch surfaces as errors in every resource; don't publish
	// that as if the database had failed.
	if ctx.Err() != nil {
		return
	}
	p.health.Report("queries", snap.QueriesErr)
	p.health.Report("transactions", snap.TransactionsErr)
	p.health.Report("locks", snap.LocksErr)
	p.hub.Publish(snap)
}

// Fetch reads one snapshot from src, running the three fetches concurrently,
// each bounded by timeout.
func Fetch(ctx context.Context, src Source, timeout time.Duration) Snapshot {
	// Each goroutine writes only its own fields; wg.Wait orders them before
	// the read. A failed fetch must leave its slice nil even if the source
	// returned partial rows alongside the error.
	start := time.Now()
	var snap Snapshot
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		fctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if q, err := src.GetActiveQueries(fctx); err != nil {
			snap.QueriesErr = err
		} else {
			snap.Queries = q
		}
	}()
	go func() {
		defer wg.Done()
		fctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if t, err := src.GetTransactions(fctx); err != nil {
			snap.TransactionsErr = err
		} else {
			snap.Transactions = t
		}
	}()
	go func() {
		defer wg.Done()
		fctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if l, err := src.GetLocks(fctx); err != nil {
			snap.LocksErr = err
		} else {
			snap.Locks = l
		}
	}()
	wg.Wait()
	snap.At = time.Now()
	snap.FetchDuration = snap.At.Sub(start)
	return snap
}
