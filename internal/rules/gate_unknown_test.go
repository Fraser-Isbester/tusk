package rules_test

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// An executor the engine has never heard of (a future webhook, a renamed
// signal) must be treated like cancel and terminate: gated, guarded and
// counted against the caps. Only *LogAction is exempt.
var _ = Describe("An unknown action", func() {
	var (
		gate *switchGate
		exec *countingExec
		ctx  = context.Background()
	)

	BeforeEach(func() { gate = &switchGate{} })

	build := func(safety rules.Safety, opts ...rules.Option) *rules.Engine {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log"}, false)
		exec = &countingExec{name: "webhook"}
		r.Action = exec
		all := append([]rules.Option{
			rules.WithRetention(5*time.Minute, 100),
			rules.WithSafety(safety),
			rules.WithDirectory(&fakeDirectory{roles: []db.RoleAttr{{Name: "app_user"}}}),
			rules.WithActionGate(gate),
		}, opts...)
		return rules.NewEngine([]rules.Rule{r}, nil, all...)
	}

	It("is offered to the gate before it runs", func() {
		engine := build(rules.Safety{})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})

		Expect(gate.actions).To(Equal([]string{"webhook"}))
		Expect(exec.count()).To(Equal(1))
	})

	It("does not run when the gate refuses", func() {
		gate.set(errors.New("no audit"))
		engine := build(rules.Safety{})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})

		Expect(exec.count()).To(BeZero())
		Expect(engine.RecentViolations()[0].LastEvent().Kind).To(Equal(rules.EventSkipped))
	})

	It("counts against the per-tick cap", func() {
		engine := build(rules.Safety{MaxActionsPerTick: 1})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7), activeQuery(8), activeQuery(9)}})

		Expect(exec.count()).To(Equal(1))
		Expect(gate.calls()).To(Equal(1), "a suppressed action is never offered to the gate")
	})

	It("is refused for a session the guards protect", func() {
		engine := build(rules.Safety{})
		q := activeQuery(7)
		q.BackendType = "walsender"
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{q}})

		Expect(exec.count()).To(BeZero())
		Expect(gate.calls()).To(BeZero())
	})

	It("is refused by a read-only engine", func() {
		engine := build(rules.Safety{}, rules.WithReadOnly())
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
		Expect(exec.count()).To(BeZero())

		v := engine.RecentViolations()[0]
		Expect(engine.ManualAction(v.ID())).To(ContainSubstring("read-only"))
		Expect(exec.count()).To(BeZero())
	})

	It("is gated when triggered manually too", func() {
		engine := build(rules.Safety{})
		gate.set(errors.New("no"))
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
		v := engine.RecentViolations()[0]
		Expect(engine.ManualAction(v.ID())).To(ContainSubstring("action blocked"))
		Expect(exec.count()).To(BeZero())
	})

	It("leaves the log action ungated, uncapped and unguarded", func() {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log"}, false)
		engine := rules.NewEngine([]rules.Rule{r}, nil, rules.WithRetention(5*time.Minute, 100),
			rules.WithSafety(rules.Safety{MaxActionsPerTick: 1}), rules.WithActionGate(gate))
		q := activeQuery(7)
		q.BackendType = "walsender"
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{q, activeQuery(8), activeQuery(9)}})

		Expect(gate.calls()).To(BeZero())
		for _, v := range engine.RecentViolations() {
			Expect(v.LastEvent().Kind).To(Equal(rules.EventSent))
		}
	})
})
