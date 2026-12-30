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

// countingExec counts executions instead of touching a database.
type countingExec struct {
	name string
	mu   sync.Mutex
	pids []int
}

func (c *countingExec) Execute(_ context.Context, _ client.Source, t client.Target) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pids = append(c.pids, t.Backend.PID)
	return nil
}
func (c *countingExec) Name() string { return c.name }
func (c *countingExec) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pids)
}

// switchGate allows or refuses on demand and records what it was asked.
type switchGate struct {
	mu      sync.Mutex
	err     error
	asked   []rules.ViolationEvent
	actions []string
}

func (g *switchGate) Authorize(_ context.Context, v rules.Violation, intent rules.ViolationEvent) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, intent)
	g.actions = append(g.actions, v.ActionName)
	return g.err
}
func (g *switchGate) set(err error) { g.mu.Lock(); g.err = err; g.mu.Unlock() }
func (g *switchGate) calls() int    { g.mu.Lock(); defer g.mu.Unlock(); return len(g.asked) }

var _ = Describe("ActionGate", func() {
	var (
		gate   *switchGate
		exec   *countingExec
		engine *rules.Engine
		ctx    = context.Background()
		snap   = rules.Snapshot{Queries: []client.Query{activeQuery(7)}}
	)

	build := func(action string, cooldown time.Duration, dryRun bool) {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: cooldown.String(), DryRun: dryRun}, false)
		exec = &countingExec{name: action}
		if action != "log" {
			r.Action = exec
		}
		engine = rules.NewEngine([]rules.Rule{r}, nil, rules.WithRetention(5*time.Minute, 100), rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}), rules.WithActionGate(gate))
	}

	BeforeEach(func() { gate = &switchGate{} })

	It("sends the action when the gate authorizes, handing it an intent with a sequence number", func() {
		build("terminate", 0, false)
		engine.Evaluate(ctx, snap)

		Expect(exec.count()).To(Equal(1))
		Expect(gate.asked).To(HaveLen(1))
		Expect(gate.asked[0].Kind).To(Equal(rules.EventIntent))
		Expect(gate.asked[0].Manual).To(BeFalse())
		Expect(gate.actions).To(Equal([]string{"terminate"}))
		v := engine.RecentViolations()[0]
		var actionSeq uint64
		for _, e := range v.Events {
			if e.Kind == rules.EventAction {
				actionSeq = e.Seq
			}
		}
		Expect(gate.asked[0].Seq).To(BeNumerically("<", actionSeq))
	})

	It("does not execute a refused action and records why", func() {
		gate.set(errors.New("disk full"))
		build("terminate", 0, false)
		engine.Evaluate(ctx, snap)

		Expect(exec.count()).To(BeZero())
		v := engine.RecentViolations()[0]
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))
		Expect(v.Events[1].Message).To(ContainSubstring("blocked by action gate"))
		Expect(v.Events[1].Message).To(ContainSubstring("disk full"))
	})

	It("gates cancel as well", func() {
		gate.set(errors.New("no"))
		build("cancel", 0, false)
		engine.Evaluate(ctx, snap)
		Expect(exec.count()).To(BeZero())
	})

	It("does not consume the cooldown, and acts on a later tick once the gate recovers", func() {
		gate.set(errors.New("down"))
		build("terminate", time.Hour, false)

		engine.Evaluate(ctx, snap)
		engine.Evaluate(ctx, snap)
		Expect(gate.calls()).To(Equal(2), "each tick asks again instead of waiting out a cooldown")
		Expect(exec.count()).To(BeZero())

		gate.set(nil)
		engine.Evaluate(ctx, snap)
		Expect(exec.count()).To(Equal(1))

		// The cooldown now applies as usual.
		engine.Evaluate(ctx, snap)
		Expect(exec.count()).To(Equal(1))
		Expect(gate.calls()).To(Equal(3))

		v := engine.RecentViolations()[0]
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventSkipped,
			rules.EventAction, rules.EventCooldown, rules.EventSent,
		}))
	})

	It("records one skipped event per streak, not one per tick", func() {
		gate.set(errors.New("down"))
		build("terminate", 0, false)
		for range 4 {
			engine.Evaluate(ctx, snap)
		}
		Expect(gate.calls()).To(Equal(4))
		Expect(eventKinds(engine.RecentViolations()[0])).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))

		gate.set(nil)
		engine.Evaluate(ctx, snap)
		gate.set(errors.New("down again"))
		engine.Evaluate(ctx, snap)
		Expect(eventKinds(engine.RecentViolations()[0])).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventSkipped, rules.EventAction, rules.EventSent, rules.EventSkipped,
		}))
	})

	It("emits the skipped event to the event sink", func() {
		gate.set(errors.New("down"))
		build("terminate", 0, false)
		sink := &recordingSink{}
		engine.SetEventSink(sink)
		engine.Evaluate(ctx, snap)
		Expect(sink.kinds()).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))
	})

	It("never gates log actions", func() {
		gate.set(errors.New("down"))
		build("log", 0, false)
		engine.Evaluate(ctx, snap)

		Expect(gate.calls()).To(BeZero())
		Expect(eventKinds(engine.RecentViolations()[0])).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventSent,
		}))
	})

	It("never gates dry-run firings", func() {
		gate.set(errors.New("down"))
		build("terminate", 0, true)
		engine.Evaluate(ctx, snap)

		Expect(gate.calls()).To(BeZero())
		Expect(exec.count()).To(BeZero())
		Expect(eventKinds(engine.RecentViolations()[0])).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction}))
	})

	It("gates manual actions, even on dry-run rules, and reports the refusal", func() {
		build("terminate", 0, true)
		engine.Evaluate(ctx, snap)

		gate.set(errors.New("down"))
		msg := engine.ManualAction(engine.ViolatedPIDs()[7].ID())
		Expect(msg).To(ContainSubstring("blocked"))
		Expect(msg).To(ContainSubstring("down"))
		Expect(exec.count()).To(BeZero())
		last := engine.RecentViolations()[0].LastEvent()
		Expect(last.Kind).To(Equal(rules.EventSkipped))
		Expect(last.Manual).To(BeTrue())
		Expect(gate.asked[len(gate.asked)-1].Manual).To(BeTrue())

		gate.set(nil)
		Expect(engine.ManualAction(engine.ViolatedPIDs()[7].ID())).To(ContainSubstring("executed terminate"))
		Expect(exec.count()).To(Equal(1))
	})

	It("authorizes everything without a gate", func() {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log"}, false)
		exec = &countingExec{name: "terminate"}
		r.Action = exec
		engine = rules.NewEngine([]rules.Rule{r}, nil, rules.WithRetention(time.Minute, 10), rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}))
		engine.Evaluate(ctx, snap)
		Expect(exec.count()).To(Equal(1))
	})
})
