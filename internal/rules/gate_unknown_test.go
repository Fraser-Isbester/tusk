package rules_test

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// targetExec records the targets it is handed, to see what the engine adds to
// them (the signal-time guard) before an action goes out.
type targetExec struct {
	countingExec
	mu2     sync.Mutex
	targets []db.Target
}

func (t *targetExec) Execute(ctx context.Context, d db.Source, tg db.Target) error {
	t.mu2.Lock()
	t.targets = append(t.targets, tg)
	t.mu2.Unlock()
	return t.countingExec.Execute(ctx, d, tg)
}

func (t *targetExec) got() []db.Target {
	t.mu2.Lock()
	defer t.mu2.Unlock()
	return append([]db.Target(nil), t.targets...)
}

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

	buildNamed := func(name string, dryRun bool, safety rules.Safety, opts ...rules.Option) *rules.Engine {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log", DryRun: dryRun}, false)
		exec = &countingExec{name: name}
		r.Action = exec
		all := append([]rules.Option{
			rules.WithRetention(5*time.Minute, 100),
			rules.WithSafety(safety),
			rules.WithDirectory(&fakeDirectory{roles: []db.RoleAttr{{Name: "app_user"}}}),
			rules.WithActionGate(gate),
		}, opts...)
		return rules.NewEngine([]rules.Rule{r}, nil, all...)
	}
	build := func(safety rules.Safety, opts ...rules.Option) *rules.Engine {
		return buildNamed("webhook", false, safety, opts...)
	}

	It("is reported as gated, but not as signaling a backend", func() {
		Expect(rules.Gated(&countingExec{name: "webhook"})).To(BeTrue())
		Expect(rules.SignalsBackend(&countingExec{name: "webhook"})).To(BeFalse())
		Expect(rules.Gated(&rules.LogAction{})).To(BeFalse())
		Expect(rules.SignalsBackend(&rules.CancelAction{})).To(BeTrue())
		Expect(rules.SignalsBackend(&rules.TerminateAction{})).To(BeTrue())
		Expect(rules.SignalsBackend(&rules.LogAction{})).To(BeFalse())
	})

	It("records on its violation that it is gated, for callers that only see the violation", func() {
		engine := buildNamed("webhook", true, rules.Safety{})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
		Expect(engine.RecentViolations()[0].ActionGated).To(BeTrue())

		logOnly := rules.NewEngine([]rules.Rule{compile(rules.RuleConfig{Name: "l", Resource: "query", When: "true", Action: "log"}, false)}, nil)
		logOnly.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
		Expect(logOnly.RecentViolations()[0].ActionGated).To(BeFalse())
	})

	It("is refused by hand when the rule's executor no longer matches the violation's recorded gating", func() {
		r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log"}, false)
		engine := rules.NewEngine([]rules.Rule{r}, nil,
			rules.WithDirectory(&fakeDirectory{roles: []db.RoleAttr{{Name: "app_user"}}}),
			rules.WithActionGate(gate))
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
		v := engine.RecentViolations()[0]
		Expect(v.ActionGated).To(BeFalse())

		// Same rule and action name, but now a gated executor: the TUI saw a
		// log action and asked for no confirmation, so nothing may run.
		exec = &countingExec{name: "log"}
		r.Action = exec
		engine.UpdateRules([]rules.Rule{r})
		Expect(engine.ManualAction(v.ID())).To(ContainSubstring("changed since this violation was recorded"))
		Expect(exec.count()).To(BeZero())
		Expect(gate.calls()).To(BeZero())
	})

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

	Describe("triggered manually", func() {
		// DryRun keeps the automatic tick from running it, so what runs below
		// is the manual path alone.
		var engine *rules.Engine
		var v rules.Violation

		fire := func(q db.Query) string {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{q}})
			Expect(exec.count()).To(BeZero(), "the dry-run tick sends nothing")
			Expect(gate.calls()).To(BeZero())
			v = engine.RecentViolations()[0]
			return engine.ManualAction(v.ID())
		}

		BeforeEach(func() { engine = buildNamed("webhook", true, rules.Safety{}) })

		It("is refused by the guards for a protected session", func() {
			q := activeQuery(7)
			q.BackendType = "walsender"
			Expect(fire(q)).To(ContainSubstring("guard"))
			Expect(exec.count()).To(BeZero())
			// The guards refuse before the gate is asked (as for cancel and
			// terminate), so no audit intent is written for an action that was
			// never going to run, and nothing records it as triggered.
			Expect(gate.calls()).To(BeZero())
			got, ok := engine.Violation(v.ID())
			Expect(ok).To(BeTrue())
			for _, ev := range got.Events {
				Expect(ev.Message).NotTo(ContainSubstring("manual trigger"))
			}
			Expect(got.LastEvent().Kind).To(Equal(rules.EventSkipped))
			Expect(got.LastEvent().Manual).To(BeTrue(), "the refusal is the attempt's only record, so it keeps its manual origin")
		})

		It("is refused when the gate refuses", func() {
			gate.set(errors.New("no"))
			Expect(fire(activeQuery(7))).To(ContainSubstring("action blocked"))
			Expect(exec.count()).To(BeZero())
			Expect(gate.calls()).To(Equal(1))
		})

		It("runs once when the gate allows it", func() {
			Expect(fire(activeQuery(7))).To(ContainSubstring("executed webhook"))
			Expect(exec.count()).To(Equal(1))
			Expect(gate.calls()).To(Equal(1))
		})
	})

	It("is decided by type, not by name: a non-log executor named log is still gated, guarded and capped", func() {
		engine := buildNamed("log", false, rules.Safety{MaxActionsPerTick: 1})
		q := activeQuery(7)
		q.BackendType = "walsender"
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{q, activeQuery(8), activeQuery(9)}})

		Expect(exec.count()).To(Equal(1), "the walsender is refused and the cap leaves one of the two clients")
		Expect(gate.actions).To(Equal([]string{"log"}), "only the one that ran was offered to the gate")
		Expect(engine.RecentViolations()).To(HaveLen(3))
	})

	Describe("the signal-time guard", func() {
		check := func(tg db.Target) {
			GinkgoHelper()
			Expect(tg.Guard.ClientBackendOnly).To(BeTrue())
			Expect(tg.Guard.ExpectApp).NotTo(BeNil(), "the app name the guards saw is pinned")
		}

		build := func(dryRun bool) (*rules.Engine, *targetExec) {
			r := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "log", DryRun: dryRun}, false)
			te := &targetExec{countingExec: countingExec{name: "webhook"}}
			r.Action = te
			return rules.NewEngine([]rules.Rule{r}, nil, rules.WithRetention(5*time.Minute, 100),
				rules.WithSafety(rules.Safety{}), rules.WithActionGate(gate)), te
		}

		It("is set on the target an unknown executor gets from the automatic path", func() {
			engine, te := build(false)
			engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
			Expect(te.got()).To(HaveLen(1))
			check(te.got()[0])
		})

		It("is set on the target an unknown executor gets from the manual path", func() {
			engine, te := build(true)
			engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{activeQuery(7)}})
			Expect(te.got()).To(BeEmpty())
			engine.ManualAction(engine.RecentViolations()[0].ID())
			Expect(te.got()).To(HaveLen(1))
			check(te.got()[0])
		})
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
