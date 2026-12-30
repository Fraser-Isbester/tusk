package view

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func previewSnap() rules.Snapshot {
	mk := func(pid int, app string, d time.Duration, text string) client.Query {
		return client.Query{
			ResourceBase: client.ResourceBase{PID: pid, User: "u", App: app, Database: "d", State: "active"},
			Duration:     d, QueryText: text,
		}
	}
	return rules.Snapshot{Queries: []client.Query{
		mk(1, "web", 10*time.Second, "SELECT 1"),
		mk(2, "web", 20*time.Second, "SELECT [red]2"),
		mk(3, "batch", time.Second, "SELECT 3"),
	}}
}

var _ = Describe("SnapshotCache", func() {
	It("stores the latest snapshot and notifies subscribers until they unsubscribe", func() {
		c := NewSnapshotCache()
		_, ok := c.Get()
		Expect(ok).To(BeFalse())
		Expect(c.HasSubscribers()).To(BeFalse())

		var calls int
		unsub := c.Subscribe(func() { calls++ })
		Expect(c.HasSubscribers()).To(BeTrue())

		c.Set(previewSnap())
		snap, ok := c.Get()
		Expect(ok).To(BeTrue())
		Expect(snap.Queries).To(HaveLen(3))
		Expect(calls).To(Equal(1))

		unsub()
		unsub() // idempotent
		c.Set(previewSnap())
		Expect(calls).To(Equal(1))
		Expect(c.HasSubscribers()).To(BeFalse())
	})

	It("lets a subscriber unsubscribe from inside its own callback", func() {
		c := NewSnapshotCache()
		var unsub func()
		unsub = c.Subscribe(func() { unsub() })
		Expect(func() { c.Set(previewSnap()) }).NotTo(Panic())
		Expect(c.HasSubscribers()).To(BeFalse())
	})

	It("treats a nil cache as empty", func() {
		var c *SnapshotCache
		_, ok := c.Get()
		Expect(ok).To(BeFalse())
		Expect(c.HasSubscribers()).To(BeFalse())
		c.Set(previewSnap())
		c.Subscribe(func() {})()
	})
})

var _ = Describe("ComputePreview", func() {
	ctx := context.Background()

	It("is idle for an empty expression", func() {
		Expect(ComputePreview(ctx, "query", "  ", previewSnap(), true).Kind).To(Equal(PreviewIdle))
	})

	It("reports compile errors inline, even before any snapshot exists", func() {
		s := ComputePreview(ctx, "query", "nope >", rules.Snapshot{}, false)
		Expect(s.Kind).To(Equal(PreviewInvalid))
		Expect(s.Err).NotTo(BeEmpty())

		s = ComputePreview(ctx, "query", "pid + 1", previewSnap(), true)
		Expect(s.Kind).To(Equal(PreviewInvalid))
	})

	It("waits for a snapshot when the expression is valid", func() {
		Expect(ComputePreview(ctx, "query", "true", rules.Snapshot{}, false).Kind).To(Equal(PreviewWaiting))
	})

	It("evaluates against the snapshot", func() {
		s := ComputePreview(ctx, "query", "app == 'web'", previewSnap(), true)
		Expect(s.Kind).To(Equal(PreviewOK))
		Expect(s.Result.Evaluated).To(Equal(3))
		Expect(s.Result.Matches).To(HaveLen(2))
	})

	It("surfaces CEL runtime errors", func() {
		s := ComputePreview(ctx, "query", "int(app) > 0", previewSnap(), true)
		Expect(s.Kind).To(Equal(PreviewOK))
		Expect(s.Result.ErrorCount).To(Equal(3))
	})

	It("reports cancellation instead of a partial result", func() {
		c, cancel := context.WithCancel(ctx)
		cancel()
		big := rules.Snapshot{Queries: make([]client.Query, 2000)}
		Expect(ComputePreview(c, "query", "true", big, true).Kind).To(Equal(PreviewCanceled))
	})
})

var _ = Describe("RenderPreview", func() {
	ctx := context.Background()

	It("shows the count, errors and rows, escaping markup in query text", func() {
		out := RenderPreview(ComputePreview(ctx, "query", "app == 'web'", previewSnap(), true))
		Expect(out).To(ContainSubstring("would match 2 of 3 queries now"))
		Expect(out).To(ContainSubstring("SELECT 1"))
		// "[red]" in the query must not be interpreted as a color tag.
		Expect(out).To(ContainSubstring("[red[]"))
	})

	It("shows the runtime error count", func() {
		out := RenderPreview(ComputePreview(ctx, "query", "int(app) > 0", previewSnap(), true))
		Expect(out).To(ContainSubstring("3 evaluation errors (counted as no match), e.g. pid 1:"))
		Expect(out).To(ContainSubstring("would match 0 of 3 queries now"))
	})

	It("caps the listed rows", func() {
		qs := make([]client.Query, 10)
		for i := range qs {
			qs[i] = client.Query{ResourceBase: client.ResourceBase{PID: i + 1}}
		}
		out := RenderPreview(ComputePreview(ctx, "query", "true", rules.Snapshot{Queries: qs}, true))
		Expect(out).To(ContainSubstring("would match 10 of 10"))
		Expect(out).To(ContainSubstring("... and 6 more"))
	})

	It("renders each non-OK kind", func() {
		Expect(RenderPreview(PreviewState{Kind: PreviewIdle})).To(ContainSubstring("Type an expression"))
		Expect(RenderPreview(PreviewState{Kind: PreviewWaiting})).To(ContainSubstring("Waiting for the first snapshot"))
		Expect(RenderPreview(PreviewState{Kind: PreviewInvalid, Err: "bad [x]\nline2"})).To(ContainSubstring("Cannot preview: bad [x[]"))
		Expect(RenderPreview(PreviewState{Kind: PreviewCanceled})).To(BeEmpty())
	})

	It("handles lock and transaction resources", func() {
		snap := rules.Snapshot{
			Transactions: []client.Transaction{{ResourceBase: client.ResourceBase{PID: 5, State: "idle in transaction"}, XactDuration: time.Minute}},
			Locks:        []client.Lock{{BlockedPID: 6, BlockingPID: 7, WaitDuration: 30 * time.Second}},
		}
		Expect(RenderPreview(ComputePreview(ctx, "transaction", "xact_duration > duration('10s')", snap, true))).
			To(ContainSubstring("would match 1 of 1 transactions now"))
		Expect(RenderPreview(ComputePreview(ctx, "lock", "wait_duration > duration('1s')", snap, true))).
			To(ContainSubstring("would match 1 of 1 locks now"))
	})
})

// fakeScheduler records scheduled work so specs fire it by hand: no timers, no sleeps.
type fakeScheduler struct {
	mu    sync.Mutex
	tasks []*fakeTask
}

type fakeTask struct {
	delay   time.Duration
	f       func()
	stopped atomic.Bool
}

func (s *fakeScheduler) schedule(d time.Duration, f func()) func() bool {
	t := &fakeTask{delay: d, f: f}
	s.mu.Lock()
	s.tasks = append(s.tasks, t)
	s.mu.Unlock()
	return func() bool { return !t.stopped.Swap(true) }
}

func (s *fakeScheduler) last() *fakeTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[len(s.tasks)-1]
}

func (s *fakeScheduler) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tasks)
}

var _ = Describe("previewRunner", func() {
	var (
		sched     *fakeScheduler
		runner    *previewRunner
		delivered chan PreviewState
		computes  atomic.Int32
		snap      rules.Snapshot
		haveSnap  bool
		compute   func(ctx context.Context, resource, expr string, s rules.Snapshot, have bool) PreviewState
	)

	BeforeEach(func() {
		sched = &fakeScheduler{}
		delivered = make(chan PreviewState, 10)
		computes.Store(0)
		snap, haveSnap = previewSnap(), true
		compute = func(ctx context.Context, resource, expr string, s rules.Snapshot, have bool) PreviewState {
			computes.Add(1)
			return ComputePreview(ctx, resource, expr, s, have)
		}
		runner = &previewRunner{
			debounce: 150 * time.Millisecond,
			schedule: sched.schedule,
			snapshot: func() (rules.Snapshot, bool) { return snap, haveSnap },
			compute: func(ctx context.Context, r, e string, s rules.Snapshot, h bool) PreviewState {
				return compute(ctx, r, e, s, h)
			},
			deliver: func(s PreviewState) { delivered <- s },
		}
	})

	It("debounces: each Submit supersedes the previous and only the last evaluates", func() {
		runner.Submit("query", "p")
		first := sched.last()
		runner.Submit("query", "pid")
		runner.Submit("query", "pid == 1")
		Expect(sched.count()).To(Equal(3))
		Expect(sched.last().delay).To(Equal(150 * time.Millisecond))
		Expect(first.stopped.Load()).To(BeTrue())

		first.f() // even if a superseded timer fires anyway, it does nothing
		Expect(computes.Load()).To(BeZero())

		sched.last().f()
		var got PreviewState
		Expect(delivered).To(Receive(&got))
		Expect(got.Kind).To(Equal(PreviewOK))
		Expect(got.Result.Matches).To(HaveLen(1))
		Expect(computes.Load()).To(Equal(int32(1)))
	})

	It("never blocks the caller of Submit, even when evaluation is slow", func() {
		release := make(chan struct{})
		compute = func(ctx context.Context, _, _ string, _ rules.Snapshot, _ bool) PreviewState {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return PreviewState{Kind: PreviewOK}
		}
		runner.Submit("query", "true")
		done := make(chan struct{})
		go func() { sched.last().f(); close(done) }() // the worker goroutine is stuck in compute
		Eventually(func() int32 { return int32(len(delivered)) }).Should(BeZero())

		returned := make(chan struct{})
		go func() { runner.Submit("query", "pid == 2"); runner.Refresh(); close(returned) }()
		Eventually(returned).Should(BeClosed())
		close(release)
		Eventually(done).Should(BeClosed())
	})

	It("latest wins: a result from a superseded in-flight evaluation is dropped and its context canceled", func() {
		started := make(chan struct{})
		canceled := make(chan struct{})
		var first atomic.Bool
		compute = func(ctx context.Context, resource, expr string, s rules.Snapshot, have bool) PreviewState {
			if first.CompareAndSwap(false, true) {
				close(started)
				<-ctx.Done()
				close(canceled)
				return PreviewState{Kind: PreviewOK, Result: rules.PreviewResult{Rule: "stale"}} // ignores cancellation
			}
			return ComputePreview(ctx, resource, expr, s, have)
		}
		runner.Submit("query", "pid == 1")
		done := make(chan struct{})
		go func() { sched.last().f(); close(done) }()
		<-started

		runner.Submit("query", "pid == 3")
		Eventually(canceled).Should(BeClosed())
		Eventually(done).Should(BeClosed())
		Expect(delivered).NotTo(Receive())

		sched.last().f()
		var got PreviewState
		Expect(delivered).To(Receive(&got))
		Expect(pidsOf(got)).To(Equal([]int{3}))
	})

	It("Refresh re-evaluates the last expression immediately against the newest snapshot", func() {
		runner.Refresh() // nothing submitted yet
		Expect(sched.count()).To(BeZero())

		haveSnap = false
		runner.Submit("query", "app == 'web'")
		sched.last().f()
		var got PreviewState
		Expect(delivered).To(Receive(&got))
		Expect(got.Kind).To(Equal(PreviewWaiting))

		haveSnap = true
		runner.Refresh()
		Expect(sched.last().delay).To(BeZero())
		sched.last().f()
		Expect(delivered).To(Receive(&got))
		Expect(got.Kind).To(Equal(PreviewOK))
		Expect(got.Result.Matches).To(HaveLen(2))
	})

	It("delivers nothing after Close", func() {
		runner.Submit("query", "true")
		task := sched.last()
		runner.Close()
		Expect(task.stopped.Load()).To(BeTrue())
		task.f()
		runner.Submit("query", "true")
		runner.Refresh()
		Expect(sched.count()).To(Equal(1))
		Expect(delivered).NotTo(Receive())
	})
})

func pidsOf(s PreviewState) []int {
	out := make([]int, 0, len(s.Result.Matches))
	for _, m := range s.Result.Matches {
		out = append(out, m.PID)
	}
	return out
}

var _ = Describe("rulePreviewPane", func() {
	var (
		cache *SnapshotCache
		sched *fakeScheduler
		pane  *rulePreviewPane
	)

	BeforeEach(func() {
		cache = NewSnapshotCache()
		sched = &fakeScheduler{}
		pane = newRulePreviewPane(nil, cache)
		pane.runner.schedule = sched.schedule
	})

	text := func() string { return pane.view.GetText(true) }

	It("subscribes to the cache and starts idle", func() {
		Expect(cache.HasSubscribers()).To(BeTrue())
		Expect(text()).To(ContainSubstring("Type an expression"))
	})

	It("previews the edited expression, and re-evaluates when a new snapshot arrives", func() {
		pane.Update("query", "app == 'web'")
		sched.last().f()
		Expect(text()).To(ContainSubstring("Waiting for the first snapshot"))

		cache.Set(previewSnap()) // new snapshot -> Refresh
		sched.last().f()
		Expect(text()).To(ContainSubstring("would match 2 of 3 queries now"))

		pane.Update("query", "nope >")
		sched.last().f()
		Expect(text()).To(ContainSubstring("Cannot preview"))
	})

	It("detaches itself once its form has gone undrawn for too long", func() {
		pane.Update("query", "true")
		pane.now = func() time.Time { return time.Now().Add(2 * previewStaleAfter) }
		before := sched.count()
		cache.Set(previewSnap())
		Expect(cache.HasSubscribers()).To(BeFalse())
		Expect(sched.count()).To(Equal(before)) // closed: no refresh scheduled
	})

	It("is a no-op when nil", func() {
		var p *rulePreviewPane
		p.Update("query", "true")
		p.Close()
	})
})

var _ = Describe("NewRuleForm preview wiring", func() {
	It("adds the preview pane only when given a snapshot cache", func() {
		noop := func(rules.RuleConfig) {}
		cache := NewSnapshotCache()

		NewRuleForm(nil, false, nil, noop, func() {})
		Expect(cache.HasSubscribers()).To(BeFalse())

		existing := &rules.RuleConfig{Name: "r", Resource: "query", When: "pid == 1", Action: "log"}
		NewRuleForm(nil, false, existing, noop, func() {}, WithSnapshots(cache))
		Expect(cache.HasSubscribers()).To(BeTrue())
	})
})

var _ = Describe("preview safety", func() {
	It("rule_preview.go cannot reach an action", func() {
		src := strings.ToLower(readFile("rule_preview.go"))
		for _, bad := range []string{"terminatebackend", "cancelquery", ".execute(", "newengine", "manualaction"} {
			Expect(src).NotTo(ContainSubstring(bad))
		}
	})
})

func readFile(name string) string {
	b, err := os.ReadFile(name) //nolint:gosec // fixed in-package file name
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}
