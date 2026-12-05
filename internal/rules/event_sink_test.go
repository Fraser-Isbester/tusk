package rules_test

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

type sunk struct {
	v rules.Violation
	e rules.ViolationEvent
}

// recordingSink is safe for concurrent use.
type recordingSink struct {
	mu   sync.Mutex
	seen []sunk
}

func (r *recordingSink) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, sunk{v, e})
}

func (r *recordingSink) kinds() []rules.EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]rules.EventKind, 0, len(r.seen))
	for _, s := range r.seen {
		out = append(out, s.e.Kind)
	}
	return out
}

var _ = Describe("EventSink", func() {
	var (
		engine *rules.Engine
		sink   *recordingSink
		ctx    = context.Background()
	)

	BeforeEach(func() {
		engine = rules.NewEngine(nil, nil, 5*time.Minute, 100)
		sink = &recordingSink{}
		engine.SetEventSink(sink)
	})

	It("emits detected, action, cooldown and sent exactly once each", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1m",
		}, false)})
		snap := rules.Snapshot{Queries: []db.Query{activeQuery(1)}}

		engine.Evaluate(ctx, snap)
		engine.Evaluate(ctx, snap) // in cooldown: nothing new

		Expect(sink.kinds()).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent,
		}))
		// Sink output matches the store's own log one-for-one.
		stored := engine.RecentViolations()[0]
		Expect(sink.seen).To(HaveLen(len(stored.Events)))
	})

	It("flags dry-run violations and sends no sent event", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "terminate", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})

		Expect(sink.kinds()).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction}))
		for _, s := range sink.seen {
			Expect(s.v.DryRun).To(BeTrue())
			Expect(s.v.ActionName).To(Equal("terminate"))
		}
	})

	It("emits closed once when the PID disappears", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})
		engine.Evaluate(ctx, rules.Snapshot{})
		engine.Evaluate(ctx, rules.Snapshot{})

		Expect(sink.kinds()).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventSent, rules.EventClosed,
		}))
		last := sink.seen[len(sink.seen)-1]
		Expect(last.v.Active).To(BeFalse())
		Expect(last.v.QuerySnap).NotTo(BeNil())
	})

	It("emits manual action events", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})
		before := len(sink.seen)

		engine.ManualAction("r", 1)

		Expect(sink.kinds()[before:]).To(Equal([]rules.EventKind{rules.EventAction, rules.EventSent}))
	})

	It("gives each event a snapshot ending at that event", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1m",
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})

		for i, s := range sink.seen {
			Expect(s.v.Events).To(HaveLen(i + 1))
			Expect(s.v.LastEvent()).To(Equal(s.e))
		}
	})

	It("is a no-op with a nil sink", func() {
		engine.SetEventSink(nil)
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		Expect(func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})
			engine.Evaluate(ctx, rules.Snapshot{})
			engine.ManualAction("r", 1)
		}).NotTo(Panic())
		Expect(sink.seen).To(BeEmpty())
	})

	It("is race-free under concurrent evaluation, manual actions and reads", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1)}})

		var wg sync.WaitGroup
		for range 4 {
			wg.Add(3)
			go func() {
				defer wg.Done()
				for range 50 {
					engine.ManualAction("r", 1)
				}
			}()
			go func() {
				defer wg.Done()
				for i := range 50 {
					engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(1 + i%2)}})
				}
			}()
			go func() {
				defer wg.Done()
				for range 50 {
					_ = engine.RecentViolations()
				}
			}()
		}
		wg.Wait()

		for _, s := range sink.seen {
			_ = s.v.LastEvent() // read the snapshot without any store lock
		}
		Expect(sink.seen).NotTo(BeEmpty())
	})
})
