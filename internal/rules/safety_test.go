package rules_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// recordingAction stands in for cancel/terminate: it records the PIDs it was
// asked to signal instead of touching a database.
type recordingAction struct {
	name string
	mu   sync.Mutex
	pids []int
}

func (a *recordingAction) Name() string { return a.name }

func (a *recordingAction) Execute(_ context.Context, _ client.Source, t client.Target) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pids = append(a.pids, t.Backend.PID)
	return nil
}

func (a *recordingAction) signaled() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]int(nil), a.pids...)
}

func clientQuery(pid int, user, app string) client.Query {
	return client.Query{
		ResourceBase: client.ResourceBase{PID: pid, User: user, App: app, State: "active", BackendType: "client backend"},
		Duration:     time.Minute,
	}
}

func eventMessages(v rules.Violation, kind rules.EventKind) []string {
	var out []string
	for _, e := range v.Events {
		if e.Kind == kind {
			out = append(out, e.Message)
		}
	}
	return out
}

func violationFor(engine *rules.Engine, pid int) rules.Violation {
	GinkgoHelper()
	for _, v := range engine.RecentViolations() {
		if v.Target.Backend.PID == pid {
			return v
		}
	}
	Fail("no violation for PID")
	return rules.Violation{}
}

var roleList = []client.RoleAttr{
	{Name: "app_user"},
	{Name: "root", Superuser: true},
	{Name: "replicator", Replication: true},
	{Name: "ops"},
}

var _ = Describe("Safety", func() {
	var (
		ctx    = context.Background()
		dir    *fakeDirectory
		action *recordingAction
	)

	BeforeEach(func() {
		dir = &fakeDirectory{roles: roleList, own: map[int]bool{}}
	})

	// build returns an engine running one `when: true` query rule whose action
	// is the recorder.
	build := func(name string, cfg rules.RuleConfig, safety rules.Safety, extra ...rules.Option) *rules.Engine {
		GinkgoHelper()
		cfg.Name, cfg.Resource, cfg.When, cfg.Action = "r", "query", "true", name
		rule := compile(cfg, false)
		action = &recordingAction{name: name}
		if name != "log" {
			// The log action is the one executor the guards and caps never apply
			// to, so it stays the real *LogAction; assert on its events instead.
			rule.Action = action
		}
		opts := append([]rules.Option{rules.WithSafety(safety), rules.WithDirectory(dir)}, extra...)
		return rules.NewEngine([]rules.Rule{rule}, nil, opts...)
	}

	Describe("backend_type guard", func() {
		DescribeTable("blocks anything but a client backend",
			func(actionName, backendType string, blocked bool) {
				engine := build(actionName, rules.RuleConfig{}, rules.DefaultSafety())
				q := clientQuery(1, "app_user", "web")
				q.BackendType = backendType
				engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})

				v := violationFor(engine, 1)
				if blocked {
					Expect(action.signaled()).To(BeEmpty())
					Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))
					Expect(v.LastEvent().Message).To(HavePrefix("action skipped: blocked by guard backend_type: "))
				} else {
					Expect(action.signaled()).To(Equal([]int{1}))
					Expect(lastKind(v)).To(Equal(rules.EventSent))
				}
			},
			Entry("terminate client", "terminate", "client backend", false),
			Entry("cancel client", "cancel", "client backend", false),
			Entry("terminate autovacuum worker", "terminate", "autovacuum worker", true),
			Entry("cancel autovacuum worker", "cancel", "autovacuum worker", true),
			Entry("terminate walsender", "terminate", "walsender", true),
			Entry("terminate background worker", "terminate", "background worker", true),
			Entry("cancel parallel worker", "cancel", "parallel worker", true),
			Entry("terminate checkpointer", "terminate", "checkpointer", true),
			Entry("terminate unknown (empty)", "terminate", "", true),
		)

		It("never applies to the log action", func() {
			engine := build("log", rules.RuleConfig{}, rules.DefaultSafety())
			q := clientQuery(1, "root", "tusk")
			q.BackendType = "walsender"
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})
			Expect(violationFor(engine, 1).LastEvent().Kind).To(Equal(rules.EventSent))
			Expect(eventMessages(violationFor(engine, 1), rules.EventSkipped)).To(BeEmpty())
		})

		It("says the monitoring role needs pg_read_all_stats when the type is hidden", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.DefaultSafety())
			q := clientQuery(1, "app_user", "web")
			q.BackendType = ""
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})
			Expect(violationFor(engine, 1).LastEvent().Message).To(ContainSubstring("pg_read_all_stats"))
		})
	})

	Describe("protected sessions", func() {
		DescribeTable("blocks cancel and terminate",
			func(safety rules.Safety, user, app, guard string) {
				for _, name := range []string{"cancel", "terminate"} {
					engine := build(name, rules.RuleConfig{}, safety)
					engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, user, app)}})
					Expect(action.signaled()).To(BeEmpty(), name)
					Expect(violationFor(engine, 1).LastEvent().Message).
						To(HavePrefix("action skipped: blocked by guard " + guard + ": "))
				}
			},
			Entry("superuser", rules.DefaultSafety(), "root", "web", "protect.superusers"),
			Entry("replication role", rules.DefaultSafety(), "replicator", "web", "protect.replication"),
			Entry("tusk application_name", rules.DefaultSafety(), "app_user", "tusk", "protect.self"),
			Entry("listed role", rules.Safety{Users: []string{"ops"}}, "ops", "web", "protect.users"),
			Entry("app glob prefix", rules.Safety{Apps: []string{"pgbackrest*"}}, "app_user", "pgbackrest-archive", "protect.apps"),
			Entry("app exact", rules.Safety{Apps: []string{"pg_dump"}}, "app_user", "pg_dump", "protect.apps"),
		)

		It("lets a role through that is not protected", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{Users: []string{"ops"}, Apps: []string{"pg_dump", "pgbackrest*"}, Superusers: true, Replication: true})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "pg_dump2")}})
			Expect(action.signaled()).To(Equal([]int{1}))
		})

		It("recognizes tusk's own connections by PID, whatever their application_name", func() {
			dir.own[7] = true
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(7, "app_user", "renamed")}})
			Expect(action.signaled()).To(BeEmpty())
			Expect(violationFor(engine, 7).LastEvent().Message).To(ContainSubstring("protect.self"))
		})

		It("protects tusk's own application_name even with everything else off", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "tusk")}})
			Expect(action.signaled()).To(BeEmpty())
		})

		It("acts on superusers once superusers: false", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{Replication: true})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "web")}})
			Expect(action.signaled()).To(Equal([]int{1}))
		})

		It("does not read roles when neither role protection is on", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "web")}})
			Expect(dir.calls).To(BeZero())
			Expect(action.signaled()).To(Equal([]int{1}))
		})

		It("reads roles once, then again only after the refresh interval", func() {
			now := time.Now()
			engine := build("terminate", rules.RuleConfig{Cooldown: ""}, rules.DefaultSafety(), rules.WithClock(func() time.Time { return now }))
			snap := rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "web")}}
			engine.Evaluate(ctx, snap)
			engine.Evaluate(ctx, snap)
			Expect(dir.calls).To(Equal(1))
			now = now.Add(61 * time.Second)
			engine.Evaluate(ctx, snap)
			Expect(dir.calls).To(Equal(2))
		})

		It("never applies to the log action", func() {
			engine := build("log", rules.RuleConfig{}, rules.Safety{Users: []string{"root"}, Superusers: true})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "tusk")}})
			Expect(violationFor(engine, 1).LastEvent().Kind).To(Equal(rules.EventSent))
		})
	})

	Describe("role lookup", func() {
		It("fails closed when the lookup fails, and recovers", func() {
			now := time.Now()
			dir.err = errors.New("boom")
			engine := build("terminate", rules.RuleConfig{}, rules.DefaultSafety(), rules.WithClock(func() time.Time { return now }))
			snap := rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "web")}}

			engine.Evaluate(ctx, snap)
			Expect(action.signaled()).To(BeEmpty())
			Expect(violationFor(engine, 1).LastEvent().Message).To(HavePrefix("action skipped: blocked by guard role_lookup: "))

			dir.err = nil
			engine.Evaluate(ctx, snap)
			Expect(action.signaled()).To(Equal([]int{1}))
		})

		It("stops trusting a stale cache once refreshes keep failing", func() {
			now := time.Now()
			engine := build("terminate", rules.RuleConfig{}, rules.DefaultSafety(), rules.WithClock(func() time.Time { return now }))
			snap := rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "web")}}
			engine.Evaluate(ctx, snap) // loads the cache
			Expect(action.signaled()).To(Equal([]int{1}))

			dir.err = errors.New("down")
			now = now.Add(2 * time.Minute) // refresh fails, cache still young enough
			engine.Evaluate(ctx, clientSnap(2))
			Expect(action.signaled()).To(Equal([]int{1, 2}))

			now = now.Add(10 * time.Minute)
			engine.Evaluate(ctx, clientSnap(3))
			Expect(action.signaled()).To(Equal([]int{1, 2}))
			Expect(violationFor(engine, 3).LastEvent().Message).To(ContainSubstring("role_lookup"))
		})

		It("fails closed for a role that is not in pg_roles", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.DefaultSafety())
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "ghost", "web")}})
			Expect(action.signaled()).To(BeEmpty())
			Expect(violationFor(engine, 1).LastEvent().Message).To(ContainSubstring("guard role_lookup"))
		})

		It("fails closed with no directory at all", func() {
			rule := compile(rules.RuleConfig{Name: "r", Resource: "query", When: "true", Action: "terminate"}, false)
			action = &recordingAction{name: "terminate"}
			rule.Action = action
			engine := rules.NewEngine([]rules.Rule{rule}, nil)
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "app_user", "web")}})
			Expect(action.signaled()).To(BeEmpty())
		})
	})

	Describe("dry-run", func() {
		It("annotates what would have been blocked and executes nothing", func() {
			engine := build("terminate", rules.RuleConfig{DryRun: true}, rules.DefaultSafety())
			q := clientQuery(1, "app_user", "web")
			q.BackendType = "autovacuum worker"
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q, clientQuery(2, "root", "web"), clientQuery(3, "app_user", "web")}})

			Expect(action.signaled()).To(BeEmpty())
			v := violationFor(engine, 1)
			Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventSkipped}))
			Expect(v.LastEvent().Message).To(HavePrefix("dry-run: would be blocked by guard backend_type: "))
			Expect(violationFor(engine, 2).LastEvent().Message).To(HavePrefix("dry-run: would be blocked by guard protect.superusers: "))
			// An unprotected session has no annotation.
			Expect(eventKinds(violationFor(engine, 3))).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction}))
		})

		It("annotates a failed role lookup instead of failing", func() {
			dir.err = errors.New("boom")
			engine := build("terminate", rules.RuleConfig{DryRun: true}, rules.DefaultSafety())
			engine.Evaluate(ctx, clientSnap(1))
			Expect(violationFor(engine, 1).LastEvent().Message).To(HavePrefix("dry-run: would be blocked by guard role_lookup: "))
		})
	})

	Describe("action caps", func() {
		var logs *bytes.Buffer

		BeforeEach(func() {
			logs = &bytes.Buffer{}
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
			DeferCleanup(func() { slog.SetDefault(prev) })
		})

		warnings := func() int { return strings.Count(logs.String(), "action cap suppressed") }

		It("suppresses beyond the per-tick cap, retries later oldest first, and keeps the cooldown free", func() {
			engine := build("terminate", rules.RuleConfig{Cooldown: "1h"}, rules.Safety{MaxActionsPerTick: 1})

			engine.Evaluate(ctx, clientSnap(10, 11, 12))
			Expect(action.signaled()).To(Equal([]int{10}))
			Expect(warnings()).To(Equal(1))

			v := violationFor(engine, 11)
			Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))
			Expect(v.LastEvent().Message).To(HavePrefix("action skipped: blocked by guard max_actions_per_tick: "))

			// 13 is newest; 12 and 11 are older and 11 is oldest. 10 is in cooldown.
			engine.Evaluate(ctx, clientSnap(13, 12, 11, 10))
			Expect(action.signaled()).To(Equal([]int{10, 11}))
			Expect(warnings()).To(Equal(2))

			engine.Evaluate(ctx, clientSnap(13, 12, 11, 10))
			Expect(action.signaled()).To(Equal([]int{10, 11, 12}))
			engine.Evaluate(ctx, clientSnap(13, 12, 11, 10))
			Expect(action.signaled()).To(Equal([]int{10, 11, 12, 13}))
			engine.Evaluate(ctx, clientSnap(13, 12, 11, 10))
			Expect(action.signaled()).To(Equal([]int{10, 11, 12, 13}))
			Expect(warnings()).To(Equal(3), "no warning on a tick that suppressed nothing")

			// The repeated suppression was logged once, then the action ran.
			Expect(eventMessages(violationFor(engine, 12), rules.EventSkipped)).To(HaveLen(1))
			Expect(eventKinds(violationFor(engine, 12))).To(Equal([]rules.EventKind{
				rules.EventDetected, rules.EventSkipped, rules.EventAction, rules.EventCooldown, rules.EventSent,
			}))
		})

		It("emits one warning per tick however many actions are suppressed", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 2})
			engine.Evaluate(ctx, clientSnap(1, 2, 3, 4, 5, 6))
			Expect(action.signaled()).To(Equal([]int{1, 2}))
			Expect(warnings()).To(Equal(1))
		})

		It("applies the per-minute cap over a sliding window, using the injected clock", func() {
			now := time.Now()
			engine := build("terminate", rules.RuleConfig{Cooldown: "1h"}, rules.Safety{MaxActionsPerMinute: 2},
				rules.WithClock(func() time.Time { return now }))

			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			Expect(action.signaled()).To(Equal([]int{1, 2}))
			Expect(violationFor(engine, 3).LastEvent().Message).To(HavePrefix("action skipped: blocked by guard max_actions_per_minute: "))

			now = now.Add(30 * time.Second)
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			Expect(action.signaled()).To(Equal([]int{1, 2}))

			now = now.Add(31 * time.Second)
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			Expect(action.signaled()).To(Equal([]int{1, 2, 3}))
		})

		It("treats 0 as unlimited", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{})
			engine.Evaluate(ctx, clientSnap(1, 2, 3, 4, 5, 6, 7, 8, 9, 10))
			Expect(action.signaled()).To(HaveLen(10))
			Expect(warnings()).To(BeZero())
		})

		It("does not cap the log action or dry-run", func() {
			engine := build("log", rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1})
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			for _, pid := range []int{1, 2, 3} {
				Expect(violationFor(engine, pid).LastEvent().Kind).To(Equal(rules.EventSent))
			}

			engine = build("terminate", rules.RuleConfig{DryRun: true}, rules.Safety{MaxActionsPerTick: 1})
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			Expect(action.signaled()).To(BeEmpty())
			Expect(eventMessages(violationFor(engine, 3), rules.EventSkipped)).To(BeEmpty())
		})

		It("spends no cap on an action a guard blocked", func() {
			engine := build("terminate", rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1, Superusers: true})
			snap := rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "web"), clientQuery(2, "app_user", "web")}}
			engine.Evaluate(ctx, snap)
			Expect(action.signaled()).To(Equal([]int{2}))
		})
	})

	Describe("manual actions", func() {
		manual := func(engine *rules.Engine, pid int) string {
			GinkgoHelper()
			return engine.ManualAction(violationFor(engine, pid).ID())
		}

		It("is not capped", func() {
			engine := build("terminate", rules.RuleConfig{DryRun: true}, rules.Safety{MaxActionsPerTick: 1, MaxActionsPerMinute: 1, Superusers: true})
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
			Expect(manual(engine, 1)).To(Equal("executed terminate on PID 1"))
			Expect(manual(engine, 2)).To(Equal("executed terminate on PID 2"))
			Expect(manual(engine, 3)).To(Equal("executed terminate on PID 3"))
		})

		It("is refused on a protected session, with the guard's message", func() {
			engine := build("terminate", rules.RuleConfig{DryRun: true}, rules.DefaultSafety())
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "web")}})
			msg := manual(engine, 1)
			Expect(msg).To(HavePrefix("action skipped: blocked by guard protect.superusers: "))
			Expect(action.signaled()).To(BeEmpty())
			Expect(violationFor(engine, 1).LastEvent()).To(And(
				HaveField("Kind", rules.EventSkipped), HaveField("Message", msg)))
		})

		It("is refused on a non-client backend", func() {
			engine := build("cancel", rules.RuleConfig{DryRun: true}, rules.DefaultSafety())
			q := clientQuery(1, "app_user", "web")
			q.BackendType = "walsender"
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})
			Expect(manual(engine, 1)).To(ContainSubstring("guard backend_type"))
		})

		It("fails closed when the role lookup fails", func() {
			dir.err = errors.New("boom")
			engine := build("terminate", rules.RuleConfig{DryRun: true}, rules.DefaultSafety())
			engine.Evaluate(ctx, clientSnap(1))
			Expect(manual(engine, 1)).To(ContainSubstring("guard role_lookup"))
			Expect(action.signaled()).To(BeEmpty())
		})

		It("allows a log action on anything", func() {
			engine := build("log", rules.RuleConfig{}, rules.DefaultSafety())
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{clientQuery(1, "root", "tusk")}})
			Expect(manual(engine, 1)).To(Equal("executed log on PID 1"))
		})
	})

	Describe("lock rules", func() {
		lockEngine := func(blockedType, blockingType string) *rules.Engine {
			rule := compile(rules.RuleConfig{Name: "r", Resource: "lock", When: "blocking_backend_type == 'walsender' || blocked_backend_type == 'client backend'", Action: "terminate"}, false)
			action = &recordingAction{name: "terminate"}
			rule.Action = action
			engine := rules.NewEngine([]rules.Rule{rule}, nil, rules.WithDirectory(dir))
			engine.Evaluate(ctx, rules.Snapshot{Locks: []client.Lock{{
				BlockedPID: 1, BlockingPID: 2,
				BlockedUser: "app_user", BlockingUser: "root",
				BlockedBackendType: blockedType, BlockingBackendType: blockingType,
			}}})
			return engine
		}

		It("guards the blocked backend, which is what the action targets", func() {
			lockEngine("client backend", "walsender")
			Expect(action.signaled()).To(Equal([]int{1}))
		})

		It("blocks when the blocked backend is not a client, whatever blocks it", func() {
			engine := lockEngine("autovacuum worker", "walsender")
			Expect(action.signaled()).To(BeEmpty())
			Expect(violationFor(engine, 1).LastEvent().Message).To(ContainSubstring("guard backend_type"))
		})
	})

	Describe("CEL fields", func() {
		It("lets a rule match on backend_type", func() {
			rule := compile(rules.RuleConfig{Name: "r", Resource: "transaction", When: "backend_type == 'client backend'", Action: "log"}, false)
			engine := rules.NewEngine([]rules.Rule{rule}, nil)
			engine.Evaluate(ctx, rules.Snapshot{Transactions: []client.Transaction{
				{ResourceBase: client.ResourceBase{PID: 1, BackendType: "client backend"}},
				{ResourceBase: client.ResourceBase{PID: 2, BackendType: "walsender"}},
			}})
			Expect(engine.RecentViolations()).To(HaveLen(1))
		})
	})
})

func clientSnap(pids ...int) rules.Snapshot {
	qs := make([]client.Query, 0, len(pids))
	for _, p := range pids {
		qs = append(qs, clientQuery(p, "app_user", "web"))
	}
	return rules.Snapshot{Queries: qs}
}

var _ = Describe("NewSafety", func() {
	ptr := func(b bool) *bool { return &b }
	num := func(n int) *int { return &n }

	It("defaults to protecting superusers and replication roles, with caps of 5 and 30", func() {
		s, err := rules.NewSafety(nil, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(s).To(Equal(rules.Safety{Superusers: true, Replication: true, MaxActionsPerTick: 5, MaxActionsPerMinute: 30}))
	})

	It("applies defaults to whatever an explicit protect block leaves out", func() {
		s, err := rules.NewSafety(&rules.ProtectConfig{Users: []string{"a"}}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Superusers).To(BeTrue())
		Expect(s.Replication).To(BeTrue())
		Expect(s.Users).To(Equal([]string{"a"}))
	})

	It("honors overrides, including 0 for unlimited", func() {
		s, err := rules.NewSafety(&rules.ProtectConfig{Superusers: ptr(false), Replication: ptr(false), Apps: []string{"x*"}}, num(0), num(7))
		Expect(err).NotTo(HaveOccurred())
		Expect(s).To(Equal(rules.Safety{Apps: []string{"x*"}, MaxActionsPerTick: 0, MaxActionsPerMinute: 7}))
	})

	DescribeTable("rejects",
		func(p *rules.ProtectConfig, tick, minute *int, msg string) {
			_, err := rules.NewSafety(p, tick, minute)
			Expect(err).To(MatchError(ContainSubstring(msg)))
		},
		Entry("disabling self", &rules.ProtectConfig{Self: ptr(false)}, nil, nil, "protect.self cannot be disabled"),
		Entry("negative per-tick cap", nil, num(-1), nil, "max_actions_per_tick"),
		Entry("negative per-minute cap", nil, nil, num(-1), "max_actions_per_minute"),
		Entry("empty role", &rules.ProtectConfig{Users: []string{""}}, nil, nil, "protect.users"),
		Entry("empty app pattern", &rules.ProtectConfig{Apps: []string{""}}, nil, nil, "protect.apps"),
	)

	It("accepts self: true", func() {
		_, err := rules.NewSafety(&rules.ProtectConfig{Self: ptr(true)}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
	})

	It("summarizes the active protections for the startup log", func() {
		s, _ := rules.NewSafety(&rules.ProtectConfig{Users: []string{"rds_admin"}}, num(0), nil)
		Expect(s.Summary()).To(And(
			ContainSubstring("superusers=true"), ContainSubstring(`"rds_admin"`),
			ContainSubstring("max_actions_per_tick=unlimited"), ContainSubstring("max_actions_per_minute=30")))
	})
})
