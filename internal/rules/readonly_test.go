package rules_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// A read-only engine is built with a nil *client.DB: any attempt to signal would
// panic, so these specs also prove nothing reaches the database.
var _ = Describe("Engine in a read-only profile", func() {
	var ctx = context.Background()

	build := func(action string) *rules.Engine {
		// The same compile step the binaries use with profile.Readonly.
		built, err := rules.BuildRules([]rules.RuleConfig{{
			Name: "copilot", Resource: "query", When: "true", Action: action,
		}}, true)
		Expect(err).NotTo(HaveOccurred())
		return rules.NewEngine(built, nil, rules.WithReadOnly())
	}

	It("reports itself read-only", func() {
		Expect(build("log").ReadOnly()).To(BeTrue())
		Expect(rules.NewEngine(nil, nil).ReadOnly()).To(BeFalse())
	})

	for _, action := range []string{"cancel", "terminate"} {
		It("annotates a "+action+" rule as dry-run and refuses to fire it manually", func() {
			engine := build(action)
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(1))
			Expect(vs[0].DryRun).To(BeTrue())

			msg := engine.ManualAction(vs[0].ID())
			Expect(msg).To(ContainSubstring("blocked by guard readonly"))
			Expect(msg).To(ContainSubstring("read-only"))

			v := engine.RecentViolations()[0]
			Expect(v.LastEvent().Kind).To(Equal(rules.EventSkipped))
			Expect(v.LastEvent().Message).To(Equal(msg))
			Expect(eventKinds(v)).NotTo(ContainElements(rules.EventAction, rules.EventSent, rules.EventError))
		})
	}

	It("still fires log actions manually", func() {
		engine := build("log")
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
		v := engine.RecentViolations()[0]
		Expect(engine.ManualAction(v.ID())).To(Equal("executed log on PID 3"))
	})

	It("refuses even when a closed violation is fired", func() {
		engine := build("terminate")
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
		id := engine.RecentViolations()[0].ID()
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{}})
		Expect(engine.ManualAction(id)).To(ContainSubstring("blocked by guard readonly"))
	})
})

var _ = Describe("Engine without WithReadOnly", func() {
	It("does not use the readonly guard for log actions", func() {
		built, err := rules.BuildRules([]rules.RuleConfig{{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}}, false)
		Expect(err).NotTo(HaveOccurred())
		engine := rules.NewEngine(built, nil)
		engine.Evaluate(context.Background(), rules.Snapshot{Queries: []client.Query{activeQuery(1)}})
		Expect(engine.ManualAction(engine.RecentViolations()[0].ID())).To(Equal("executed log on PID 1"))
	})
})
