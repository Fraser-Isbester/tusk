package main

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// fakeSource is a test snapshotter returning canned data (and optional errors).
// It is safe for concurrent use because the poller calls it from its own goroutine.
type fakeSource struct {
	mu       sync.Mutex
	queries  []client.Query
	txns     []client.Transaction
	locks    []client.Lock
	queryErr error
	txnErr   error
	lockErr  error
	calls    int
}

func (f *fakeSource) GetActiveQueries(_ context.Context) ([]client.Query, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.queries, f.queryErr
}
func (f *fakeSource) GetTransactions(_ context.Context) ([]client.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.txns, f.txnErr
}
func (f *fakeSource) GetLocks(_ context.Context) ([]client.Lock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.locks, f.lockErr
}

func (f *fakeSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func mustRule(name, resource, expr, action string) rules.Rule {
	built, err := rules.BuildRules([]rules.RuleConfig{
		{Name: name, Resource: resource, When: expr, Action: action, DryRun: true},
	}, false)
	Expect(err).NotTo(HaveOccurred())
	return built[0]
}

var _ = Describe("evaluate", func() {
	var engine *rules.Engine

	BeforeEach(func() {
		// nil db is safe: every rule is dry-run, so no action touches the DB.
		engine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100))
		engine.UpdateRules([]rules.Rule{
			mustRule("slow-query", "query", "duration > duration('1s')", "cancel"),
			mustRule("long-tx", "transaction", "xact_duration > duration('30s')", "log"),
		})
	})

	It("records violations from the snapshot", func() {
		snap := watch.Snapshot{
			Queries: []client.Query{
				{ResourceBase: client.ResourceBase{PID: 42, State: "active"}, Duration: 5 * time.Second},
			},
		}
		evaluate(context.Background(), engine, snap)

		violations := engine.RecentViolations()
		Expect(violations).To(HaveLen(1))
		Expect(violations[0].RuleName).To(Equal("slow-query"))
		Expect(violations[0].Target.Backend.PID).To(Equal(42))
	})

	It("continues evaluating healthy resources when one fetch errored", func() {
		snap := watch.Snapshot{
			QueriesErr: errors.New("connection reset"),
			Transactions: []client.Transaction{
				{ResourceBase: client.ResourceBase{PID: 10, State: "idle in transaction"}, XactDuration: 60 * time.Second},
			},
		}
		// Must not panic despite the query fetch error; the transaction still matches.
		Expect(func() { evaluate(context.Background(), engine, snap) }).NotTo(Panic())

		violations := engine.RecentViolations()
		Expect(violations).To(HaveLen(1))
		Expect(violations[0].RuleName).To(Equal("long-tx"))
		Expect(violations[0].Target.Backend.PID).To(Equal(10))
	})

	It("neither closes violations nor acts on a tick whose fetches all failed", func() {
		built, err := rules.BuildRules([]rules.RuleConfig{
			{Name: "q", Resource: "query", When: "true", Action: "log", Cooldown: "1h"},
			{Name: "tx", Resource: "transaction", When: "true", Action: "log", Cooldown: "1h"},
		}, false)
		Expect(err).NotTo(HaveOccurred())
		engine.UpdateRules(built)
		ctx := context.Background()
		good := watch.Snapshot{
			Queries:      []client.Query{{ResourceBase: client.ResourceBase{PID: 42, State: "active"}}},
			Transactions: []client.Transaction{{ResourceBase: client.ResourceBase{PID: 10, State: "idle in transaction"}}},
		}
		sent := []rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent}
		kinds := func() [][]rules.EventKind {
			vs := engine.RecentViolations()
			out := make([][]rules.EventKind, 0, len(vs))
			for _, v := range vs {
				k := make([]rules.EventKind, 0, len(v.Events))
				for _, e := range v.Events {
					k = append(k, e.Kind)
				}
				out = append(out, k)
			}
			return out
		}

		evaluate(ctx, engine, good)
		Expect(kinds()).To(Equal([][]rules.EventKind{sent, sent}))

		down := errors.New("connection reset")
		res := evaluate(ctx, engine, watch.Snapshot{QueriesErr: down, TransactionsErr: down, LocksErr: down})
		Expect(res.failed()).To(ConsistOf("queries", "transactions", "locks"))
		Expect(kinds()).To(Equal([][]rules.EventKind{sent, sent}))
		Expect(engine.ViolatedPIDs()).To(SatisfyAll(HaveKey(42), HaveKey(10)))

		evaluate(ctx, engine, good)
		Expect(kinds()).To(Equal([][]rules.EventKind{sent, sent}))

		evaluate(ctx, engine, watch.Snapshot{Queries: []client.Query{}, Transactions: []client.Transaction{}, Locks: []client.Lock{}})
		closed := []rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent, rules.EventClosed}
		Expect(kinds()).To(Equal([][]rules.EventKind{closed, closed}))
	})
})

var _ = Describe("runDaemon", func() {
	var engine *rules.Engine

	BeforeEach(func() {
		engine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100))
	})

	It("evaluates once immediately and returns when the context is canceled", func() {
		engine.UpdateRules([]rules.Rule{mustRule("r", "query", "true", "log")})
		src := &fakeSource{
			queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 1, State: "active"}}},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// An hour-long interval: only the initial fetch can explain a violation.
		done := make(chan error, 1)
		go func() { done <- runDaemon(ctx, engine, src, time.Hour, nil) }()

		Eventually(engine.ViolatedPIDs).WithTimeout(2 * time.Second).Should(HaveKey(1))
		cancel()
		Eventually(done, 2*time.Second).Should(Receive(BeNil()))
		Expect(src.callCount()).To(Equal(1))
	})

	It("keeps polling every interval while a source keeps failing", func() {
		engine.UpdateRules([]rules.Rule{mustRule("long-tx", "transaction", "xact_duration > duration('30s')", "log")})
		src := &fakeSource{
			queryErr: errors.New("connection reset"),
			txns: []client.Transaction{
				{ResourceBase: client.ResourceBase{PID: 10, State: "idle in transaction"}, XactDuration: 60 * time.Second},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- runDaemon(ctx, engine, src, 10*time.Millisecond, nil) }()

		Eventually(engine.ViolatedPIDs).WithTimeout(2 * time.Second).Should(HaveKey(10))
		Eventually(src.callCount).WithTimeout(2 * time.Second).Should(BeNumerically(">=", 3))
		cancel()
		Eventually(done, 2*time.Second).Should(Receive(BeNil()))
	})
})

// fetch reads one snapshot from src synchronously, as the poller would.
func fetch(src snapshotter) watch.Snapshot {
	return watch.Fetch(context.Background(), src, watch.DefaultFetchTimeout)
}
