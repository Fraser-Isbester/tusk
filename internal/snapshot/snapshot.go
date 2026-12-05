// Package snapshot owns the single polling loop that reads pg_stat_activity
// state (queries, transactions, locks) and fans each result out to every
// consumer: list views, detail views, the rules engine and the daemon.
package snapshot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
)

const (
	// maxFetchTimeout bounds one fetch regardless of how long the interval is.
	maxFetchTimeout = 5 * time.Second
	// minFetchTimeout keeps very short intervals (tests, tuskd -i 50ms) from
	// turning every slow-but-healthy query into a timeout.
	minFetchTimeout = time.Second
)

// Source is what the poller reads from; *db.DB satisfies it.
type Source interface {
	GetActiveQueries(ctx context.Context) ([]db.Query, error)
	GetTransactions(ctx context.Context) ([]db.Transaction, error)
	GetLocks(ctx context.Context) ([]db.Lock, error)
}

// Snapshot is one tick's view of activity. A resource whose fetch failed has a
// non-nil error and a nil slice; consumers must not treat that as "empty".
// Slices are shared between subscribers and must be treated as read-only.
type Snapshot struct {
	At           time.Time
	Queries      []db.Query
	Transactions []db.Transaction
	Locks        []db.Lock

	QueriesErr, TransactionsErr, LocksErr error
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

type subscriber struct {
	ch chan Snapshot
}

// Poller fetches snapshots on an interval and publishes them to subscribers.
type Poller struct {
	src Source

	mu        sync.Mutex
	interval  time.Duration
	paused    bool
	latest    Snapshot
	hasLatest bool
	subs      map[*subscriber]struct{}

	refresh chan struct{} // buffered(1): coalesced out-of-band fetch requests
	wake    chan struct{} // buffered(1): interval changed, re-arm the timer
}

// NewPoller returns a poller that reads src every interval once Run is called.
func NewPoller(src Source, interval time.Duration) *Poller {
	return &Poller{
		src:      src,
		interval: interval,
		subs:     make(map[*subscriber]struct{}),
		refresh:  make(chan struct{}, 1),
		wake:     make(chan struct{}, 1),
	}
}

// Run blocks until ctx is canceled. It fetches immediately (even if paused, so
// consumers have data to show), then on every interval unless paused. Run must
// not be called concurrently with itself.
func (p *Poller) Run(ctx context.Context) {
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
// closes the channel). The channel holds one snapshot and is latest-wins: a
// slow subscriber loses stale snapshots rather than blocking the poller. If a
// snapshot already exists it is delivered immediately, so a late subscriber
// (a view being opened) does not wait a full interval. The cancel func is
// idempotent.
func (p *Poller) Subscribe() (<-chan Snapshot, func()) {
	s := &subscriber{ch: make(chan Snapshot, 1)}

	p.mu.Lock()
	p.subs[s] = struct{}{}
	if p.hasLatest {
		s.ch <- p.latest
	}
	p.mu.Unlock()

	cancel := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, ok := p.subs[s]; ok {
			delete(p.subs, s)
			close(s.ch)
		}
	}
	return s.ch, cancel
}

// Latest returns the most recent snapshot, if any fetch has completed.
func (p *Poller) Latest() (Snapshot, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.latest, p.hasLatest
}

// Refresh requests an immediate out-of-band fetch. It never blocks and
// repeated requests before the fetch starts coalesce into one. It works while
// paused.
func (p *Poller) Refresh() {
	select {
	case p.refresh <- struct{}{}:
	default:
	}
}

// SetPaused pauses or resumes interval ticks. Refresh still fetches.
func (p *Poller) SetPaused(paused bool) {
	p.mu.Lock()
	p.paused = paused
	p.mu.Unlock()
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
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout(p.Interval()))
	defer cancel()

	var snap Snapshot
	// A failed fetch must leave its slice nil even if the source returned
	// partial rows alongside the error.
	if q, err := p.src.GetActiveQueries(fctx); err != nil {
		snap.QueriesErr = err
	} else {
		snap.Queries = q
	}
	if t, err := p.src.GetTransactions(fctx); err != nil {
		snap.TransactionsErr = err
	} else {
		snap.Transactions = t
	}
	if l, err := p.src.GetLocks(fctx); err != nil {
		snap.LocksErr = err
	} else {
		snap.Locks = l
	}

	// Shutdown mid-fetch surfaces as errors in every resource; don't publish
	// that as if the database had failed.
	if ctx.Err() != nil {
		return
	}
	snap.At = time.Now()
	p.publish(snap)
}

func (p *Poller) publish(snap Snapshot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.latest, p.hasLatest = snap, true
	for s := range p.subs {
		select {
		case s.ch <- snap:
		default:
			// Full: drop the stale snapshot. Only this goroutine (under p.mu)
			// sends, so the slot is free after the drain.
			select {
			case <-s.ch:
			default:
			}
			s.ch <- snap
		}
	}
}

func fetchTimeout(interval time.Duration) time.Duration {
	return max(minFetchTimeout, min(interval, maxFetchTimeout))
}
