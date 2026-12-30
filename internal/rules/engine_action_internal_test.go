package rules

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

// blockingAction stands in for a database round trip: it signals when it has
// started, then waits to be released or for its context to end.
type blockingAction struct {
	started chan struct{}
	release chan struct{}
}

func newBlockingAction() *blockingAction {
	return &blockingAction{started: make(chan struct{}), release: make(chan struct{})}
}

// The doubles below are not *LogAction, so the engine treats them as any
// gated action: they get a client-backend session and no protected roles.
func (a *blockingAction) Name() string { return "log" }

func (a *blockingAction) Execute(ctx context.Context, _ client.Source, _ client.Target) error {
	close(a.started)
	select {
	case <-a.release:
		return ctx.Err() // nil unless the engine handed us a canceled context
	case <-ctx.Done():
		return ctx.Err()
	}
}

// failingAction fails every execution with a fixed error.
type failingAction struct{ err error }

func (a failingAction) Name() string { return "log" }
func (a failingAction) Execute(context.Context, client.Source, client.Target) error {
	return a.err
}

type countingAction struct{ calls *int }

func (a countingAction) Name() string { return "log" }
func (a countingAction) Execute(context.Context, client.Source, client.Target) error {
	*a.calls++
	return nil
}

var _ = Describe("Engine action outcomes", func() {
	snap := Snapshot{Queries: []client.Query{{
		ResourceBase: client.ResourceBase{PID: 1, State: "active", BackendType: "client backend"}, Duration: time.Minute,
	}}}

	run := func(err error) Violation {
		built, berr := BuildRules([]RuleConfig{{Name: "r", Resource: "query", When: "true", Action: "log"}}, false)
		Expect(berr).NotTo(HaveOccurred())
		built[0].Action = failingAction{err: err}
		engine := NewEngine(built, nil, WithRetention(5*time.Minute, 100), WithSafety(Safety{}))
		engine.Evaluate(context.Background(), snap)
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		return vs[0]
	}

	It("records a gone target as skipped, not sent or failed", func() {
		v := run(client.ErrBackendGone)
		Expect(v.LastEvent().Kind).To(Equal(EventSkipped))
		Expect(v.LastEvent().Message).To(ContainSubstring("gone or was reused"))
	})

	It("records an unknown identity as skipped with the privilege hint", func() {
		v := run(client.ErrIdentityUnknown)
		Expect(v.LastEvent().Kind).To(Equal(EventSkipped))
		Expect(v.LastEvent().Message).To(ContainSubstring("pg_read_all_stats"))
	})

	It("says a visible session with no query start has none, not that a grant is missing", func() {
		built, berr := BuildRules([]RuleConfig{{Name: "r", Resource: "query", When: "true", Action: "log"}}, false)
		Expect(berr).NotTo(HaveOccurred())
		built[0].Action = failingAction{err: client.ErrIdentityUnknown}
		engine := NewEngine(built, nil, WithRetention(5*time.Minute, 100), WithSafety(Safety{}))
		visible := client.ResourceBase{PID: 1, State: "active", BackendType: "client backend", BackendStart: time.Now().Add(-time.Hour)}
		engine.Evaluate(context.Background(), Snapshot{Queries: []client.Query{{ResourceBase: visible, Duration: time.Minute}}})

		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		Expect(vs[0].LastEvent().Kind).To(Equal(EventSkipped))
		Expect(vs[0].LastEvent().Message).To(ContainSubstring("no query start"))
		Expect(vs[0].LastEvent().Message).NotTo(ContainSubstring("pg_read_all_stats"))
	})

	It("starts no action once the caller is canceled", func() {
		calls := 0
		built, err := BuildRules([]RuleConfig{{Name: "r", Resource: "query", When: "true", Action: "log"}}, false)
		Expect(err).NotTo(HaveOccurred())
		built[0].Action = countingAction{calls: &calls}
		engine := NewEngine(built, nil, WithRetention(5*time.Minute, 100), WithSafety(Safety{}))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		engine.Evaluate(ctx, snap)

		Expect(calls).To(BeZero())
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		Expect(vs[0].LastEvent().Kind).To(Equal(EventSkipped))
	})

	It("records any other failure as an error", func() {
		v := run(context.DeadlineExceeded)
		Expect(v.LastEvent().Kind).To(Equal(EventError))
	})
})

var _ = Describe("Engine action context", func() {
	var (
		engine *Engine
		action *blockingAction
		snap   = Snapshot{Queries: []client.Query{{
			ResourceBase: client.ResourceBase{PID: 1, State: "active", BackendType: "client backend"}, Duration: time.Minute,
		}}}
	)

	BeforeEach(func() {
		built, err := BuildRules([]RuleConfig{{Name: "r", Resource: "query", When: "true", Action: "log"}}, false)
		Expect(err).NotTo(HaveOccurred())
		action = newBlockingAction()
		built[0].Action = action
		engine = NewEngine(built, nil, WithRetention(5*time.Minute, 100), WithSafety(Safety{}))
	})

	lastKind := func() EventKind {
		GinkgoHelper()
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		return vs[0].LastEvent().Kind
	}

	It("records sent, not error, when the caller is canceled while the action is in flight", func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			engine.Evaluate(ctx, snap)
		}()
		Eventually(action.started).Should(BeClosed())

		cancel() // daemon shutdown arrives mid-action
		close(action.release)

		Eventually(done).Should(BeClosed())
		Expect(lastKind()).To(Equal(EventSent))
	})

	It("bounds a hung action by the action timeout", func() {
		engine.actionTimeout = 100 * time.Millisecond
		start := time.Now()
		engine.Evaluate(context.Background(), snap) // never released

		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
		Expect(lastKind()).To(Equal(EventError))
		vs := engine.RecentViolations()
		Expect(vs[0].LastEvent().Message).To(ContainSubstring("deadline exceeded"))
	})
})
