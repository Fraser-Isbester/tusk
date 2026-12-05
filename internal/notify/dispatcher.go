package notify

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/rules"
)

const (
	defaultQueueSize    = 256
	defaultFlushTimeout = 5 * time.Second
	maxAttempts         = 3
	baseBackoff         = 500 * time.Millisecond
	maxBackoff          = 10 * time.Second
	maxRetryAfter       = 30 * time.Second
	// dedupeSweepAt is the table size past which expired dedupe entries are purged.
	dedupeSweepAt = 1024
)

// Options configures a Dispatcher. The zero value is usable.
type Options struct {
	Clock        Clock    // default RealClock
	Observer     Observer // default none
	QueueSize    int      // per notifier; default 256
	FlushTimeout time.Duration
	// Jitter maps a computed backoff to the delay actually waited; the
	// default picks uniformly from [d/2, d].
	Jitter func(time.Duration) time.Duration
}

// Dispatcher routes violation events to notifiers. Each notifier owns a
// bounded queue drained by one worker goroutine, so enqueueing never blocks
// the caller. It implements rules.EventSink.
type Dispatcher struct {
	clock    Clock
	obs      Observer
	queueMax int
	flush    time.Duration
	jitter   func(time.Duration) time.Duration

	rootCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu      sync.RWMutex
	profile string
	workers map[string]*worker
	routes  map[string][]string
	closed  bool
}

var _ rules.EventSink = (*Dispatcher)(nil)

// NewDispatcher returns a dispatcher with no notifiers; install them with Apply.
func NewDispatcher(o Options) *Dispatcher {
	d := &Dispatcher{
		clock: o.Clock, obs: o.Observer, queueMax: o.QueueSize, flush: o.FlushTimeout, jitter: o.Jitter,
		workers: map[string]*worker{},
		routes:  map[string][]string{},
	}
	if d.clock == nil {
		d.clock = RealClock{}
	}
	if d.queueMax <= 0 {
		d.queueMax = defaultQueueSize
	}
	if d.flush <= 0 {
		d.flush = defaultFlushTimeout
	}
	if d.jitter == nil {
		d.jitter = func(b time.Duration) time.Duration { return b/2 + rand.N(b/2+1) } //nolint:gosec // jitter, not security
	}
	d.rootCtx, d.cancel = context.WithCancel(context.Background())
	return d
}

// Apply swaps the notifier set and routing to plan. Notifiers present in both
// keep their queue and worker (queued messages go out through the new
// definition); notifiers absent from plan flush what they hold, then stop.
func (d *Dispatcher) Apply(plan Plan) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.profile = plan.Profile
	d.routes = plan.Routes

	keep := make(map[string]bool, len(plan.Specs))
	for _, s := range plan.Specs {
		keep[s.Name] = true
		if w, ok := d.workers[s.Name]; ok {
			w.setSpec(s)
			continue
		}
		w := d.newWorker(s)
		d.workers[s.Name] = w
		if d.obs != nil {
			d.obs.Added(s.Name)
			d.obs.QueueLength(s.Name, 0)
		}
		d.start(w)
	}
	for name, w := range d.workers {
		if !keep[name] {
			delete(d.workers, name)
			d.retire(w, false)
		}
	}
}

// Shutdown stops accepting events, flushes every queue until the flush
// timeout, then drops what is left (counted and logged by each worker).
func (d *Dispatcher) Shutdown() {
	d.mu.Lock()
	d.closed = true
	for name, w := range d.workers {
		delete(d.workers, name)
		d.retire(w, true)
	}
	d.mu.Unlock()
	d.wg.Wait()
	d.cancel()
}

// retire asks w to flush and exit, and bounds the flush; d.mu need not be held.
func (d *Dispatcher) retire(w *worker, shutdown bool) {
	w.stop(shutdown)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		select {
		case <-w.done:
		case <-d.clock.After(d.flush):
			w.cancel()
			<-w.done
		}
	}()
}

func (d *Dispatcher) start(w *worker) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		w.run()
	}()
}

// ViolationEvent implements rules.EventSink. It never blocks on delivery.
func (d *Dispatcher) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	ev := EventName(v, e)
	if ev == "" {
		return
	}
	d.mu.RLock()
	names := d.routes[v.RuleName]
	targets := make([]*worker, 0, len(names))
	for _, n := range names {
		if w, ok := d.workers[n]; ok {
			targets = append(targets, w)
		}
	}
	profile := d.profile
	d.mu.RUnlock()
	if len(targets) == 0 {
		return
	}

	msg := Message{Profile: profile, Event: ev, Record: audit.NewRecord(v, e)}
	for _, w := range targets {
		w.offer(msg)
	}
}

// dedupeKey identifies one event kind of one violation. The violation id, not
// the pid, so a new violation on a reused or re-offending backend is not hidden
// by the previous one's notification.
type dedupeKey struct {
	rule  string
	id    uint64
	event string
}

type worker struct {
	name string
	d    *Dispatcher
	ctx  context.Context
	// cancel aborts an in-flight delivery or backoff wait.
	cancel context.CancelFunc
	wake   chan struct{}
	done   chan struct{}

	mu           sync.Mutex
	spec         Spec
	queue        []Message
	stopping     bool
	shutdown     bool // stopping because the daemon is exiting, not because of a reload
	aborted      int  // messages cut off mid-delivery by cancel
	lastAccepted time.Time
	seen         map[dedupeKey]time.Time
}

func (d *Dispatcher) newWorker(s Spec) *worker {
	ctx, cancel := context.WithCancel(d.rootCtx)
	return &worker{
		name: s.Name, d: d, ctx: ctx, cancel: cancel, spec: s,
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
		seen: map[dedupeKey]time.Time{},
	}
}

func (w *worker) setSpec(s Spec) {
	w.mu.Lock()
	w.spec = s
	w.mu.Unlock()
}

// stop asks the worker to flush and exit. shutdown distinguishes process
// shutdown from a reload removing the notifier, which only affects the log.
// A stopping worker stops publishing the queue gauge: the name may already
// belong to a new worker, whose value must not be overwritten.
func (w *worker) stop(shutdown bool) {
	w.mu.Lock()
	w.stopping = true
	w.shutdown = shutdown
	if w.d.obs != nil {
		w.d.obs.QueueLength(w.name, 0)
	}
	w.mu.Unlock()
	w.signal()
}

func (w *worker) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *worker) count(result string) {
	if w.d.obs != nil {
		w.d.obs.Count(w.name, result)
	}
}

// offer applies filtering, rate limiting and the queue bound. It never blocks.
func (w *worker) offer(m Message) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || !w.spec.On[m.Event] {
		return
	}

	now := w.d.clock.Now()
	key := dedupeKey{m.Record.Rule, m.Record.ViolationID, m.Event}
	if dd := w.spec.Dedupe; dd > 0 {
		if t, ok := w.seen[key]; ok && now.Sub(t) < dd {
			w.count(ResultSuppressed)
			return
		}
	}
	// min_interval never applies to the outcome of an action: sent and error
	// are bounded by rule cooldowns, and hiding them would leave an operator
	// seeing "detected" with no sign the action ran or failed. They also do
	// not restart the interval for the events that are limited.
	limited := m.Event != EventSent && m.Event != EventError
	if mi := w.spec.MinInterval; limited && mi > 0 && !w.lastAccepted.IsZero() && now.Sub(w.lastAccepted) < mi {
		w.count(ResultSuppressed)
		return
	}
	if w.spec.Dedupe > 0 {
		if len(w.seen) >= dedupeSweepAt {
			for k, t := range w.seen {
				if now.Sub(t) >= w.spec.Dedupe {
					delete(w.seen, k)
				}
			}
		}
		w.seen[key] = now
	}
	if limited {
		w.lastAccepted = now
	}

	if len(w.queue) >= w.d.queueMax {
		w.queue = w.queue[1:]
		w.count(ResultDropped)
	}
	w.queue = append(w.queue, m)
	w.queueLen()
	w.signal()
}

// queueLen publishes the queue length; w.mu must be held.
func (w *worker) queueLen() {
	if w.d.obs != nil && !w.stopping {
		w.d.obs.QueueLength(w.name, len(w.queue))
	}
}

func (w *worker) run() {
	defer close(w.done)
	defer w.cancel() // release the context's registration with its parent on every exit path
	for {
		w.mu.Lock()
		if len(w.queue) == 0 {
			if w.stopping {
				w.mu.Unlock()
				return
			}
			w.mu.Unlock()
			select {
			case <-w.wake:
				continue
			case <-w.ctx.Done():
				w.finish()
				return
			}
		}
		if w.ctx.Err() != nil {
			w.mu.Unlock()
			w.finish()
			return
		}
		m := w.queue[0]
		w.queue = w.queue[1:]
		n := w.spec.Notifier
		// A reload may have narrowed on: since this message was queued.
		wanted := w.spec.On[m.Event]
		w.queueLen()
		w.mu.Unlock()

		if !wanted {
			w.count(ResultSuppressed)
			continue
		}
		w.deliver(n, m)
	}
}

// finish accounts for everything cut off by cancellation.
func (w *worker) finish() {
	w.mu.Lock()
	lost := len(w.queue) + w.aborted
	w.queue, w.aborted = nil, 0
	shutdown := w.shutdown
	w.queueLen()
	w.mu.Unlock()
	if lost == 0 {
		return
	}
	for range lost {
		w.count(ResultDropped)
	}
	if shutdown {
		slog.Warn("notifications dropped at shutdown", "notifier", w.name, "count", lost)
	} else {
		slog.Warn("notifications dropped: notifier removed by reload and its flush deadline passed", "notifier", w.name, "count", lost)
	}
}

func (w *worker) deliver(n Notifier, m Message) {
	var err error
	for attempt := 1; ; attempt++ {
		if err = n.Notify(w.ctx, m); err == nil {
			w.count(ResultDelivered)
			return
		}
		if w.ctx.Err() != nil {
			w.abort()
			return
		}
		de := asDeliveryError(err)
		if de == nil || !de.Retryable || attempt >= maxAttempts {
			break
		}
		delay := w.d.jitter(min(baseBackoff<<(attempt-1), maxBackoff))
		delay = max(delay, min(de.RetryAfter, maxRetryAfter))
		slog.Debug("notification attempt failed, retrying", "notifier", w.name, "attempt", attempt, "delay", delay.String(), "err", err)
		select {
		case <-w.d.clock.After(delay):
		case <-w.ctx.Done():
			w.abort()
			return
		}
	}
	w.count(ResultFailed)
	slog.Warn("notification failed", "notifier", w.name, "rule", m.Record.Rule, "event", m.Event, "err", err)
}

func (w *worker) abort() {
	w.mu.Lock()
	w.aborted++
	w.mu.Unlock()
	w.finish()
}
