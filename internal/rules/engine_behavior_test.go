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

func eventKinds(v rules.Violation) []rules.EventKind {
	kinds := make([]rules.EventKind, 0, len(v.Events))
	for _, e := range v.Events {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

func lastKind(v rules.Violation) rules.EventKind { return v.LastEvent().Kind }

func compile(cfg rules.RuleConfig, readonly bool) rules.Rule {
	GinkgoHelper()
	built, err := rules.BuildRules([]rules.RuleConfig{cfg}, readonly)
	Expect(err).NotTo(HaveOccurred())
	return built[0]
}

func activeQuery(pid int) client.Query {
	return client.Query{ResourceBase: client.ResourceBase{PID: pid, State: "active", BackendType: "client backend", User: "app_user"}, Duration: time.Minute}
}

// Lifecycle semantics of the engine's audit log. The engine is built with a nil
// *client.DB throughout: only the log action (which ignores the DB) or dry-run rules
// are used, so any accidental real execution would panic the spec.
var _ = Describe("Engine lifecycle", func() {
	var (
		engine *rules.Engine
		ctx    = context.Background()
	)

	BeforeEach(func() {
		engine = rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100),
			rules.WithDirectory(&fakeDirectory{roles: []client.RoleAttr{{Name: "app_user"}}}))
	})

	single := func() rules.Violation {
		GinkgoHelper()
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		return vs[0]
	}

	It("acts on every evaluation when no cooldown is configured", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		snap := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}

		for range 3 {
			engine.Evaluate(ctx, snap)
		}
		Expect(eventKinds(single())).To(Equal([]rules.EventKind{
			rules.EventDetected,
			rules.EventAction, rules.EventSent,
			rules.EventAction, rules.EventSent,
			rules.EventAction, rules.EventSent,
		}))
	})

	It("acts once per cooldown window and records the cooldown", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1h",
		}, false)})
		snap := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}

		for range 3 {
			engine.Evaluate(ctx, snap)
		}
		v := single()
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent,
		}))
		Expect(v.Events[3].Message).To(Equal("executed log on PID 1"))
	})

	It("never executes a dry-run rule, and says so in the log", func() {
		// terminate + nil DB: executing would panic.
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "terminate", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(1)}})

		v := single()
		Expect(v.DryRun).To(BeTrue())
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction}))
		Expect(v.Events[1].Message).To(ContainSubstring("dry-run=true"))
	})

	It("never executes when the profile is readonly, even if the rule is not dry-run", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "transaction", When: "true", Action: "terminate",
		}, true)})
		Expect(func() {
			engine.Evaluate(ctx, rules.Snapshot{Transactions: []client.Transaction{{ResourceBase: client.ResourceBase{PID: 1}}}})
		}).NotTo(Panic())
		Expect(single().DryRun).To(BeTrue())
	})

	It("treats an expression that errors at runtime as a non-match", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "int(app) > 0", Action: "log",
		}, false)})
		q := activeQuery(1)
		q.App = "not-a-number"
		Expect(func() { engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}}) }).NotTo(Panic())
		Expect(engine.RecentViolations()).To(BeEmpty())
	})

	It("matches on sqlcommenter tags and blocking info", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", Action: "log", DryRun: true,
			When: "route.startsWith('/admin') && framework == 'rails' && blocked_by == 99",
		}, false)})
		hit := activeQuery(1)
		hit.Comment = client.SQLComment{Route: "/admin/users", Framework: "rails"}
		hit.BlockedBy = 99
		miss := activeQuery(2)
		miss.Comment = client.SQLComment{Route: "/public", Framework: "rails"}
		miss.BlockedBy = 99

		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{hit, miss}})
		Expect(single().Target.Backend.PID).To(Equal(1))
	})

	It("refreshes the resource snapshot on each re-match", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		q := activeQuery(1)
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})
		q.Duration = 2 * time.Hour
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{q}})

		v := single()
		Expect(v.QuerySnap).NotTo(BeNil())
		Expect(v.QuerySnap.Duration).To(Equal(2 * time.Hour))
	})

	It("closes a violation when its own resource type no longer shows it, even if the backend is still around", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(5)}})
		// Next tick PID 5 is still blocking someone, but it is no longer a query.
		engine.Evaluate(ctx, rules.Snapshot{Locks: []client.Lock{{BlockedPID: 6, BlockingPID: 5}}})
		Expect(engine.ViolatedPIDs()).NotTo(HaveKey(5))

		v := single()
		Expect(v.Active).To(BeFalse())
		Expect(v.LastEvent().Kind).To(Equal(rules.EventClosed))
	})

	It("neither closes violations nor re-fires actions when a resource's fetch failed for a tick", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1h",
		}, false)})
		good := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}
		engine.Evaluate(ctx, good)
		// The queries fetch failed: nil slice, non-nil error.
		engine.Evaluate(ctx, rules.Snapshot{QueriesErr: errors.New("connection reset")})
		engine.Evaluate(ctx, good)

		v := single()
		Expect(v.Active).To(BeTrue())
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{
			rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent,
		}))
	})

	It("does not re-fire a cooling-down action when a closed violation is re-recorded", func() {
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1h",
		}, false)})
		good := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}
		engine.Evaluate(ctx, good)
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{}}) // a real (successful) empty tick closes it
		engine.Evaluate(ctx, good)

		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(2))
		Expect(eventKinds(vs[0])).NotTo(ContainElement(rules.EventSent)) // still cooling down
	})

	It("opens a new violation when a PID re-matches after its previous one closed", func() {
		// MarkActive used to recompute Active for every stored violation, closed
		// ones included, so a closed violation was silently resurrected (no
		// event) whenever its PID showed up again — including a recycled PID
		// belonging to an unrelated backend — and got a second "closed" event
		// later.
		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
		}, false)})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(5)}})
		engine.Evaluate(ctx, rules.Snapshot{})
		engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(5)}})

		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(2))
		Expect(vs[0].Active).To(BeTrue()) // newest first
		Expect(vs[1].Active).To(BeFalse())
	})

	Describe("backend identity", func() {
		t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
		queryAt := func(_ int, start time.Time) client.Query {
			q := activeQuery(7)
			q.BackendStart = start
			return q
		}
		txnAt := func(pid int, x time.Time) client.Transaction {
			return client.Transaction{ResourceBase: client.ResourceBase{PID: pid, BackendStart: t0}, XactStart: x}
		}

		It("treats a reused PID with a new BackendStart as a new violation without inheriting cooldown", func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "r", Resource: "query", When: "true", Action: "log", Cooldown: "1h",
			}, false)})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{queryAt(7, t0)}})
			// Same PID, different backend, on the very next tick.
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{queryAt(7, t0.Add(time.Minute))}})

			vs := engine.RecentViolations() // newest first
			Expect(vs).To(HaveLen(2))
			Expect(vs[1].Active).To(BeFalse())
			Expect(vs[1].LastEvent().Kind).To(Equal(rules.EventClosed))
			Expect(vs[0].Active).To(BeTrue())
			Expect(vs[0].Target.Backend.BackendStart).To(Equal(t0.Add(time.Minute)))
			// The new backend's action fired immediately despite the 1h cooldown.
			Expect(eventKinds(vs[0])).To(Equal([]rules.EventKind{
				rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventSent,
			}))
		})

		It("opens a new transaction violation when the same backend starts a new transaction", func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "r", Resource: "transaction", When: "true", Action: "log", Cooldown: "1h",
			}, false)})
			engine.Evaluate(ctx, rules.Snapshot{Transactions: []client.Transaction{txnAt(9, t0.Add(time.Second))}})
			engine.Evaluate(ctx, rules.Snapshot{Transactions: []client.Transaction{txnAt(9, t0.Add(time.Second))}})
			Expect(engine.RecentViolations()).To(HaveLen(1))

			// T1 committed; the same backend is now in T2.
			engine.Evaluate(ctx, rules.Snapshot{Transactions: []client.Transaction{txnAt(9, t0.Add(time.Minute))}})
			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(2))
			Expect(vs[0].Target.Start).To(Equal(t0.Add(time.Minute)))
			Expect(eventKinds(vs[0])).To(ContainElement(rules.EventSent)) // cooldown not inherited
			// T1's violation is closed although PID 9 is still live.
			Expect(vs[1].Active).To(BeFalse())
			Expect(vs[1].LastEvent().Kind).To(Equal(rules.EventClosed))
			Expect(vs[0].Active).To(BeTrue())
		})

		It("opens a new query violation when the same backend runs a newer query, and closes the old one", func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "r", Resource: "query", When: "true", Action: "log", DryRun: true,
			}, false)})
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{queryAt(7, t0)}})
			newer := queryAt(7, t0)
			newer.QueryStart = t0.Add(time.Minute)
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{newer}})

			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(2))
			Expect(vs[1].Active).To(BeFalse())
			Expect(vs[0].Active).To(BeTrue())
		})

		It("keys lock violations on the blocked backend's identity", func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "r", Resource: "lock", When: "true", Action: "log", DryRun: true,
			}, false)})
			lock := client.Lock{BlockedPID: 6, BlockedStart: t0, BlockingPID: 5, BlockingStart: t0}
			engine.Evaluate(ctx, rules.Snapshot{Locks: []client.Lock{lock}})
			lock.BlockedStart = t0.Add(time.Minute) // PID 6 reused
			engine.Evaluate(ctx, rules.Snapshot{Locks: []client.Lock{lock}})

			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(2))
			Expect(vs[0].Target.Backend).To(Equal(client.BackendID{PID: 6, BackendStart: t0.Add(time.Minute)}))
			Expect(vs[1].Active).To(BeFalse())
		})
	})

	Describe("ManualAction", func() {
		BeforeEach(func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "copilot", Resource: "query", When: "true", Action: "log", DryRun: true,
			}, false)})
		})

		It("reports an unknown violation id", func() {
			Expect(engine.ManualAction(12345)).To(Equal("violation not found"))
		})

		It("executes a dry-run rule's action on demand and appends to its log", func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
			v := single()
			Expect(engine.ManualAction(v.ID())).To(Equal("executed log on PID 3"))

			v = single()
			Expect(eventKinds(v)).To(Equal([]rules.EventKind{
				rules.EventDetected, rules.EventAction, rules.EventAction, rules.EventSent,
			}))
			Expect(v.Events[2].Message).To(ContainSubstring("manual trigger"))
		})

		It("acts on the violation that was selected, not the newest one for that backend", func() {
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "copilot", Resource: "transaction", When: "true", Action: "log", DryRun: true,
			}, false)})
			t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
			txn := func(x time.Time) client.Transaction {
				return client.Transaction{ResourceBase: client.ResourceBase{PID: 4, BackendStart: t0}, XactStart: x}
			}
			// Both transactions are live, so both violations are open.
			both := []client.Transaction{txn(t0.Add(time.Second)), txn(t0.Add(time.Minute))}
			engine.Evaluate(ctx, rules.Snapshot{Transactions: both})
			vs := engine.RecentViolations() // newest first
			Expect(vs).To(HaveLen(2))

			engine.ManualAction(vs[1].ID()) // the older row

			after := engine.RecentViolations()
			Expect(eventKinds(after[1])).To(ContainElement(rules.EventSent))
			Expect(eventKinds(after[0])).NotTo(ContainElement(rules.EventSent))
		})

		It("refuses a closed violation, and says so in the log", func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
			id := single().ID()
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{}}) // the query is over

			Expect(engine.ManualAction(id)).To(ContainSubstring("violation closed; target no longer matches"))
			v := single()
			Expect(v.LastEvent().Kind).To(Equal(rules.EventSkipped))
			Expect(eventKinds(v)).NotTo(ContainElement(rules.EventSent))
		})

		It("refuses, and says so in the log, when the rule was removed", func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
			id := single().ID()
			engine.UpdateRules(nil)

			Expect(engine.ManualAction(id)).To(ContainSubstring(`rule "copilot" no longer exists`))
			Expect(lastKind(single())).To(Equal(rules.EventSkipped))
		})

		It("refuses when the rule's action changed since the violation was recorded", func() {
			engine.Evaluate(ctx, rules.Snapshot{Queries: []client.Query{activeQuery(3)}})
			id := single().ID()
			// terminate with a nil DB would panic if it were executed.
			engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
				Name: "copilot", Resource: "query", When: "true", Action: "terminate", DryRun: true,
			}, false)})

			msg := engine.ManualAction(id)
			Expect(msg).To(ContainSubstring(`now runs "terminate"`))
			Expect(msg).To(ContainSubstring(`recorded "log"`))
			Expect(lastKind(single())).To(Equal(rules.EventSkipped))
			Expect(eventKinds(single())).NotTo(ContainElement(rules.EventSent))
		})
	})

	It("is safe to read violations while evaluating (run with -race)", func() {
		// The engine appends Events while the TUI reads RecentViolations from
		// another goroutine; every append has to hold the store's mutex.

		engine.UpdateRules([]rules.Rule{compile(rules.RuleConfig{
			Name: "r", Resource: "query", When: "true", Action: "log",
		}, false)})
		snap := rules.Snapshot{Queries: []client.Query{activeQuery(1)}}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 200 {
				engine.Evaluate(ctx, snap)
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				for _, v := range engine.RecentViolations() {
					_ = len(v.Events)
				}
			}
		}()
		wg.Wait()
	})
})
