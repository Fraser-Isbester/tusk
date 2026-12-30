package notify_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func TestNotify(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Notify Suite")
}

// fakeClock is a manually advanced notify.Clock.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	rest := c.timers[:0]
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			t.ch <- c.now
		} else {
			rest = append(rest, t)
		}
	}
	c.timers = rest
}

// Waiting is the number of pending timers.
func (c *fakeClock) Waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// recorder is a notify.Observer that keeps counts.
type recorder struct {
	mu     sync.Mutex
	counts map[string]int
	queue  map[string]int
	added  []string
}

func newRecorder() *recorder {
	return &recorder{counts: map[string]int{}, queue: map[string]int{}}
}

func (r *recorder) Added(n string) { r.mu.Lock(); r.added = append(r.added, n); r.mu.Unlock() }
func (r *recorder) Count(n, res string) {
	r.mu.Lock()
	r.counts[n+"/"+res]++
	r.mu.Unlock()
}
func (r *recorder) QueueLength(n string, l int) { r.mu.Lock(); r.queue[n] = l; r.mu.Unlock() }
func (r *recorder) Get(n, res string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[n+"/"+res]
}
func (r *recorder) Queue(n string) int { r.mu.Lock(); defer r.mu.Unlock(); return r.queue[n] }

// fakeNotifier records messages and can block until released.
type fakeNotifier struct {
	mu      sync.Mutex
	got     []notify.Message
	started chan struct{} // receives once per Notify call when non-nil
	gate    chan struct{} // Notify waits for a receive/close when non-nil
	err     error
}

func (f *fakeNotifier) Notify(ctx context.Context, m notify.Message) error {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, m)
	return f.err
}

func (f *fakeNotifier) Messages() []notify.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notify.Message(nil), f.got...)
}

func (f *fakeNotifier) PIDs() []int {
	msgs := f.Messages()
	pids := make([]int, 0, len(msgs))
	for _, m := range msgs {
		pids = append(pids, m.Record.PID)
	}
	return pids
}

// request is what the test receiver saw.
type request struct {
	Path   string
	Header http.Header
	Body   []byte
}

// receiver is an httptest server that replies with scripted status codes
// (the last one repeats) and records every request.
type receiver struct {
	*httptest.Server
	mu       sync.Mutex
	reqs     []request
	statuses []int
	headers  map[string]string
}

func newReceiver(statuses ...int) *receiver {
	r := &receiver{statuses: statuses}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.reqs = append(r.reqs, request{Path: req.URL.Path, Header: req.Header.Clone(), Body: body})
		i := min(len(r.reqs)-1, len(r.statuses)-1)
		code := r.statuses[i]
		for k, v := range r.headers {
			w.Header().Set(k, v)
		}
		r.mu.Unlock()
		w.WriteHeader(code)
	}))
	DeferCleanup(r.Close)
	return r
}

func (r *receiver) Requests() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.reqs...)
}

func (r *receiver) Count() int { return len(r.Requests()) }

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func captureLogs() *syncBuffer {
	buf := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	DeferCleanup(func() { slog.SetDefault(old) })
	return buf
}

func env(vars map[string]string) notify.Env {
	return notify.Env{
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Version:   "v9.9.9",
	}
}

func mustPlan(cfgs map[string]notify.Config, rs []rules.RuleConfig, e notify.Env) notify.Plan {
	GinkgoHelper()
	p, err := notify.NewPlan("prod", cfgs, rs, e)
	Expect(err).NotTo(HaveOccurred())
	return p
}

// stop returns a cleanup that shuts d down, advancing the fake clock so a
// worker parked in a backoff or flush wait cannot hang the suite.
func stop(d *notify.Dispatcher, clk *fakeClock) func() {
	return func() {
		done := make(chan struct{})
		go func() { d.Shutdown(); close(done) }()
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
				clk.Advance(10 * time.Second)
			}
		}
	}
}

func routeTo(rule string, notifiers ...string) []rules.RuleConfig {
	return []rules.RuleConfig{{Name: rule, Notify: notifiers}}
}

var evTime = time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

func violation(rule string, pid int, dry bool) rules.Violation {
	return rules.Violation{
		RuleName: rule, ResourceType: rules.ResourceQuery, Target: client.BackendTarget(client.BackendID{PID: pid}), ActionName: "terminate", DryRun: dry,
		QuerySnap: &client.Query{
			ResourceBase: client.ResourceBase{PID: pid, User: "app", App: "billing", Database: "prod", State: "idle in transaction"},
			QueryText:    "SELECT 1",
		},
	}
}

type capturingSink struct{ v rules.Violation }

func (c *capturingSink) ViolationEvent(v rules.Violation, _ rules.ViolationEvent) { c.v = v }

var (
	idMu    sync.Mutex
	idStore = rules.NewViolationStore(time.Hour, 100000)
	idSink  = &capturingSink{}
	idSeq   int
)

func init() { idStore.SetEventSink(idSink) }

// storedViolation returns a violation carrying a fresh violation id, which
// only a ViolationStore can assign. Reuse the returned value for more events
// of the same violation.
func storedViolation(rule string, pid int, dry bool) rules.Violation {
	idMu.Lock()
	defer idMu.Unlock()
	idSeq++
	v := violation(rule, idSeq, dry) // unique internal pid: always a new violation
	v.Events = []rules.ViolationEvent{event(rules.EventDetected)}
	idStore.RecordOrUpdate(v, 0)
	out := idSink.v
	out.Target = client.BackendTarget(client.BackendID{PID: pid})
	return out
}

func event(kind rules.EventKind) rules.ViolationEvent {
	return rules.ViolationEvent{Time: evTime, Kind: kind, Message: "m", Seq: 3}
}

func newDispatcher(clock *fakeClock, obs notify.Observer, queue int) *notify.Dispatcher {
	return notify.NewDispatcher(notify.Options{
		Clock: clock, Observer: obs, QueueSize: queue,
		Jitter: func(d time.Duration) time.Duration { return d },
	})
}

// manualPlan builds a plan around a fake notifier with the given policy.
func manualPlan(name string, n notify.Notifier, on []string, dedupe, minInterval time.Duration) notify.Plan {
	set := map[string]bool{}
	for _, e := range on {
		set[e] = true
	}
	return notify.Plan{
		Profile: "prod",
		Specs:   []notify.Spec{{Name: name, Notifier: n, On: set, Dedupe: dedupe, MinInterval: minInterval}},
		Routes:  map[string][]string{"r": {name}},
	}
}
