package rules_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// Guards is the check the TUI applies to c and t before it offers a dialog; the
// engine applies the same one to manual actions.
var _ = Describe("Guards", func() {
	subj := func(user, app string) rules.Subject {
		return rules.Subject{PID: 50, BackendType: "client backend", User: user, App: app}
	}
	dir := func() *fakeDirectory {
		return &fakeDirectory{
			roles: []client.RoleAttr{
				{Name: "app_user"}, {Name: "root", Superuser: true}, {Name: "repl", Replication: true},
			},
			own: map[int]bool{99: true},
		}
	}
	guards := func(s rules.Safety, d *fakeDirectory) *rules.Guards {
		g := rules.NewGuards(s, d)
		g.Refresh(context.Background())
		return g
	}

	It("lets an ordinary client session through", func() {
		Expect(guards(rules.DefaultSafety(), dir()).Check(subj("app_user", "web"))).To(BeNil())
	})

	DescribeTable("refuses, naming the guard",
		func(s rules.Safety, subject rules.Subject, wantGuard string) {
			r := guards(s, dir()).Check(subject)
			Expect(r).NotTo(BeNil())
			Expect(r.Guard).To(Equal(wantGuard))
			Expect(r.Message()).To(ContainSubstring(wantGuard))
		},
		Entry("a superuser", rules.DefaultSafety(), subj("root", "psql"), "protect.superusers"),
		Entry("a replication role", rules.DefaultSafety(), subj("repl", "walreceiver"), "protect.replication"),
		Entry("a listed role", rules.Safety{Users: []string{"app_user"}}, subj("app_user", "web"), "protect.users"),
		Entry("a listed application", rules.Safety{Apps: []string{"pg_dump*"}}, subj("app_user", "pg_dump_nightly"), "protect.apps"),
		Entry("tusk by application_name", rules.DefaultSafety(), subj("app_user", "tusk"), "protect.self"),
		Entry("a background worker", rules.DefaultSafety(),
			rules.Subject{PID: 50, BackendType: "autovacuum worker", User: "app_user"}, "backend_type"),
		Entry("a session whose backend type is hidden", rules.DefaultSafety(),
			rules.Subject{PID: 50, User: "app_user"}, "backend_type"),
	)

	It("refuses one of tusk's own pooled connections whatever it calls itself", func() {
		r := guards(rules.DefaultSafety(), dir()).Check(rules.Subject{PID: 99, BackendType: "client backend", User: "app_user", App: "renamed"})
		Expect(r).NotTo(BeNil())
		Expect(r.Guard).To(Equal("protect.self"))
	})

	It("refuses when the role list has not been loaded, rather than passing", func() {
		g := rules.NewGuards(rules.DefaultSafety(), dir())
		r := g.Check(subj("root", "psql"))
		Expect(r).NotTo(BeNil())
		Expect(r.Guard).To(Equal("role_lookup"))
	})

	It("does not need the role list when superusers and replication are not protected", func() {
		g := rules.NewGuards(rules.Safety{}, dir())
		Expect(g.Check(subj("root", "psql"))).To(BeNil())
	})

	It("puts the same protections on the target for the signal statement", func() {
		Expect(rules.NewGuards(rules.DefaultSafety(), dir()).SignalGuard()).To(Equal(
			client.Guard{ClientBackendOnly: true, NotSuperuser: true, NotReplication: true}))
		Expect(rules.NewGuards(rules.Safety{}, dir()).SignalGuard()).To(Equal(client.Guard{ClientBackendOnly: true}))
	})

	It("is the engine's own check", func() {
		d := dir()
		engine := rules.NewEngine(nil, nil, rules.WithDirectory(d))
		engine.Guards().Refresh(context.Background())
		r := engine.Guards().Check(subj("root", "psql"))
		Expect(r).NotTo(BeNil())
		Expect(r.Guard).To(Equal("protect.superusers"))
	})

	It("names the guard behind a signal-time refusal", func() {
		Expect(rules.GuardedRefusal(&client.GuardedError{PID: 1, Reason: "superuser"}).Guard).To(Equal("protect.superusers"))
		Expect(rules.GuardedRefusal(&client.GuardedError{PID: 1, Reason: "replication"}).Guard).To(Equal("protect.replication"))
		Expect(rules.GuardedRefusal(&client.GuardedError{PID: 1, Reason: "backend_type"}).Guard).To(Equal("backend_type"))
		Expect(rules.GuardedRefusal(&client.GuardedError{PID: 1, Reason: "role_unknown"}).Guard).To(Equal("role_lookup"))
	})
})

var _ = Describe("ManualActionExpecting", func() {
	var (
		engine *rules.Engine
		ctx    = context.Background()
	)
	BeforeEach(func() {
		engine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100),
			rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}))
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "copilot", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
	})

	It("finds a violation by id", func() {
		v := engine.RecentViolations()[0]
		got, ok := engine.Violation(v.ID())
		Expect(ok).To(BeTrue())
		Expect(got.RuleName).To(Equal("copilot"))
		_, ok = engine.Violation(99999)
		Expect(ok).To(BeFalse())
	})

	It("fires the violation it was shown", func() {
		v := engine.RecentViolations()[0]
		Expect(engine.ManualActionExpecting(v.ID(), "log", v.Target)).To(Equal("executed log on PID 3"))
	})

	It("sends nothing when the target is not the one that was shown", func() {
		v := engine.RecentViolations()[0]
		other := v.Target
		other.Backend.PID = 4
		msg := engine.ManualActionExpecting(v.ID(), "log", other)
		Expect(msg).To(ContainSubstring("changed since it was shown"))
		Expect(eventKinds(engine.RecentViolations()[0])).NotTo(ContainElement(rules.EventSent))
	})

	It("logs a refusal made outside the engine as skipped", func() {
		v := engine.RecentViolations()[0]
		engine.NoteSkipped(v.ID(), "PID 3 not signaled: blocked by guard protect.apps")
		got, _ := engine.Violation(v.ID())
		last := got.Events[len(got.Events)-1]
		Expect(last.Kind).To(Equal(rules.EventSkipped))
		Expect(last.Message).To(ContainSubstring("protect.apps"))
		Expect(last.Manual).To(BeTrue(), "a refusal made in the UI is of a manual attempt")
	})

	It("sends nothing when the action is not the one that was shown", func() {
		v := engine.RecentViolations()[0]
		msg := engine.ManualActionExpecting(v.ID(), "terminate", v.Target)
		Expect(msg).To(ContainSubstring("changed since it was shown"))
		Expect(eventKinds(engine.RecentViolations()[0])).NotTo(ContainElement(rules.EventSent))
	})
})
