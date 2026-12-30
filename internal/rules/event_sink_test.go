package rules_test

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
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
		engine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100), rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}))
		sink = &recordingSink{}
		engine.SetEventSink(sink)
	})

	It("emits detected, action, cooldown and sent exactly once each", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1m",
		}, false)})
		snap := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}

		engine.Evaluate(ctx, snap)
		engine.Evaluate(ctx, snap) // in cooldown: nothing new

		Expect(sink.kinds()).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent,
		}))
		// Sink output matches the store's own log kind-for-kind, in order.
		stored := engine.RecentViolations()[0]
		Expect(sink.kinds()).To(Equal(eventKinds(stored)))
		for i, s := range sink.seen {
			Expect(s.e).To(Equal(stored.Events[i]))
		}
	})

	It("flags dry-run violations and sends no sent event", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "terminate", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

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
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})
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
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})
		before := len(sink.seen)

		engine.ManualAction(engine.ViolatedPIDs()[1].ID())

		Expect(sink.kinds()[before:]).To(Equal([]rules.EventKind{rules.EventAction, rules.EventSent}))
	})

	It("hands the sink a violation copy without its event log, stamped with increasing seq", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1m",
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

		Expect(sink.seen).NotTo(BeEmpty())
		for i, s := range sink.seen {
			Expect(s.v.Events).To(BeNil())
			Expect(s.v.QuerySnap).NotTo(BeNil())
			Expect(s.e.Seq).To(Equal(uint64(i + 1)))
			Expect(s.v.ID()).To(Equal(sink.seen[0].v.ID()))
		}
	})

	It("emits an error event, and no sent event, when the action fails", func() {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log"}, false)
		r.Action = failingAction{}
		engine.UpdateRules([]rules.Rule{r})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

		Expect(sink.kinds()).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventError}))
		Expect(sink.seen[2].e.Message).To(ContainSubstring("boom"))
	})

	It("marks manual events and does not mark engine events", func() {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true}, false)
		r.Action = failingAction{}
		engine.UpdateRules([]rules.Rule{r})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})
		engine.ManualAction(engine.ViolatedPIDs()[1].ID())

		for i, s := range sink.seen {
			Expect(s.e.Manual).To(Equal(i >= 2), "event %d (%s)", i, s.e.Kind)
		}
		Expect(sink.kinds()[2:]).To(Equal([]rules.EventKind{rules.EventAction, rules.EventError}))
	})

	It("gives a late-installed sink only later events, with no backfill", func() {
		engine.SetEventSink(nil)
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

		engine.SetEventSink(sink)
		Expect(sink.seen).To(BeEmpty())
		engine.Evaluate(ctx, rules.Snapshot{})
		Expect(sink.kinds()).To(Equal([]rules.EventKind{rules.EventClosed}))
	})

	Describe("violation cap", func() {
		var capEngine *rules.Engine

		BeforeEach(func() {
			capEngine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 2), rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}))
			capEngine.SetEventSink(sink)
			capEngine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1h",
			}, false)})
		})

		// byViolation groups emitted kinds by violation id.
		byViolation := func() map[uint64][]sunk {
			out := map[uint64][]sunk{}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			for _, s := range sink.seen {
				out[s.v.ID()] = append(out[s.v.ID()], s)
			}
			return out
		}

		It("closes an active violation it must evict, exactly once", func() {
			capEngine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1), activeQuery(2), activeQuery(3)}})

			var evicted []sunk
			for _, s := range sink.seen {
				if s.e.Kind == rules.EventClosed {
					evicted = append(evicted, s)
				}
			}
			Expect(evicted).To(HaveLen(1))
			Expect(evicted[0].v.Target.Backend.PID).To(Equal(1))
			Expect(evicted[0].e.Message).To(Equal("evicted: violation cap reached"))
			Expect(evicted[0].v.Active).To(BeFalse())

			// Everything ends: every detected has exactly one closed.
			capEngine.Evaluate(ctx, rules.Snapshot{})
			groups := byViolation()
			Expect(groups).To(HaveLen(3))
			for id, evs := range groups {
				var kinds []rules.EventKind
				for _, s := range evs {
					kinds = append(kinds, s.e.Kind)
				}
				Expect(kinds[0]).To(Equal(rules.EventDetected), "violation %d", id)
				Expect(kinds).To(ContainElement(rules.EventClosed))
				closed := 0
				for _, k := range kinds {
					if k == rules.EventClosed {
						closed++
					}
				}
				Expect(closed).To(Equal(1), "violation %d: %v", id, kinds)
			}
		})

		It("evicts inactive violations first, without a second closed event", func() {
			capEngine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1), activeQuery(2)}})
			capEngine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(2)}}) // pid 1 closes
			capEngine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(2), activeQuery(3)}})

			// pid 2 stayed active and was never evicted.
			Expect(capEngine.ViolatedPIDs()).To(HaveKey(2))
			Expect(capEngine.ViolatedPIDs()).To(HaveKey(3))
			for _, s := range sink.seen {
				if s.e.Kind == rules.EventClosed {
					Expect(s.v.Target.Backend.PID).To(Equal(1))
					Expect(s.e.Message).To(Equal("target gone"))
				}
			}
			// The cooldown still holds for pid 2: it was not re-detected.
			detected := 0
			for _, k := range sink.kinds() {
				if k == rules.EventDetected {
					detected++
				}
			}
			Expect(detected).To(Equal(3))
		})
	})

	It("is a no-op with a nil sink", func() {
		engine.SetEventSink(nil)
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		Expect(func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})
			engine.Evaluate(ctx, rules.Snapshot{})
			engine.ManualAction(engine.ViolatedPIDs()[1].ID())
		}).NotTo(Panic())
		Expect(sink.seen).To(BeEmpty())
	})

	It("is race-free under concurrent evaluation, manual actions and reads", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

		var wg sync.WaitGroup
		for range 4 {
			wg.Add(3)
			go func() {
				defer wg.Done()
				for range 50 {
					engine.ManualAction(engine.ViolatedPIDs()[1].ID())
				}
			}()
			go func() {
				defer wg.Done()
				for i := range 50 {
					engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1 + i%2)}})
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

		// Every stamped event reached the sink exactly once: seqs are the
		// contiguous range 1..N with no duplicates or gaps.
		sink.mu.Lock()
		defer sink.mu.Unlock()
		seqs := map[uint64]bool{}
		for _, s := range sink.seen {
			Expect(seqs).NotTo(HaveKey(s.e.Seq))
			seqs[s.e.Seq] = true
		}
		for n := uint64(1); n <= uint64(len(sink.seen)); n++ {
			Expect(seqs).To(HaveKey(n))
		}
	})
})

type failingAction struct{}

func (failingAction) Execute(context.Context, client.Source, client.Target) error {
	return errors.New("boom")
}
func (failingAction) Name() string { return "terminate" }
