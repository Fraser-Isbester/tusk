package rules_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("ViolationStore", func() {
	var store *rules.ViolationStore

	BeforeEach(func() {
		store = rules.NewViolationStore(5*time.Minute, 100)
	})

	makeViolation := func(ruleName string, pid int) rules.Violation {
		return rules.Violation{
			RuleName:     ruleName,
			ResourceType: rules.ResourceQuery,
			Target:       client.QueryTarget(client.BackendID{PID: pid}, time.Time{}),
			Expression:   "duration > duration('5s')",
			ActionName:   "cancel",
			Active:       true,
			Events: []rules.ViolationEvent{
				{Time: time.Now(), Kind: rules.EventDetected, Message: "detected"},
			},
		}
	}

	live := func(pids ...int) rules.LiveSet {
		m := map[client.TargetKey]bool{}
		for _, p := range pids {
			m[client.QueryTarget(client.BackendID{PID: p}, time.Time{}).Key()] = true
		}
		return rules.LiveSet{Queries: m, Transactions: map[client.TargetKey]bool{}, Locks: map[client.TargetKey]bool{}}
	}

	Describe("AppendEvents", func() {
		sent := rules.ViolationEvent{Time: time.Now(), Kind: rules.EventSent, Message: "sent"}

		It("lands on the right violation after the store's slice has grown", func() {
			id, _ := store.RecordOrUpdate(makeViolation("target", 1), 0)
			// Enough later violations to reallocate the backing array, which a
			// pointer taken at record time would no longer point into.
			for pid := 2; pid < 60; pid++ {
				store.RecordOrUpdate(makeViolation("other", pid), 0)
			}
			Expect(store.AppendEvents(id, sent)).To(BeTrue())

			var target rules.Violation
			for _, v := range store.Recent() {
				if v.RuleName == "target" {
					target = v
				}
			}
			Expect(target.Events).To(HaveLen(2))
			Expect(target.LastEvent().Kind).To(Equal(rules.EventSent))
		})

		It("reports false once the violation was trimmed away", func() {
			small := rules.NewViolationStore(5*time.Minute, 1)
			id, _ := small.RecordOrUpdate(makeViolation("old", 1), 0)
			small.RecordOrUpdate(makeViolation("new", 2), 0)
			Expect(small.AppendEvents(id, sent)).To(BeFalse())
			Expect(small.Recent()[0].Events).To(HaveLen(1))
		})

		It("does not change a copy Recent already returned", func() {
			id, _ := store.RecordOrUpdate(makeViolation("r", 1), 0)
			before := store.Recent()[0]
			before.Events[0].Message = "edited by reader"
			store.AppendEvents(id, sent)
			Expect(before.Events).To(HaveLen(1))
			Expect(store.Recent()[0].Events[0].Message).To(Equal("detected"))
		})
	})

	Describe("RecordOrUpdate", func() {
		It("records a new violation and allows action", func() {
			v := makeViolation("slow-query", 100)
			_, shouldAct := store.RecordOrUpdate(v, 0)
			Expect(shouldAct).To(BeTrue())
			recent := store.Recent()
			Expect(recent).To(HaveLen(1))
			Expect(recent[0].RuleName).To(Equal("slow-query"))
			Expect(recent[0].Target.Backend.PID).To(Equal(100))
		})

		It("returns an existing active violation on subsequent calls", func() {
			v := makeViolation("slow-query", 100)
			first, _ := store.RecordOrUpdate(v, 0)
			second, shouldAct := store.RecordOrUpdate(v, 0)
			Expect(shouldAct).To(BeTrue())
			Expect(second).To(Equal(first))
			Expect(store.Recent()).To(HaveLen(1))
		})

		It("respects cooldown and suppresses duplicate actions", func() {
			v := makeViolation("slow-query", 100)
			_, shouldAct := store.RecordOrUpdate(v, 10*time.Minute)
			Expect(shouldAct).To(BeTrue())

			_, shouldAct = store.RecordOrUpdate(v, 10*time.Minute)
			Expect(shouldAct).To(BeFalse())
		})

		It("allows action after cooldown expires", func() {
			shortStore := rules.NewViolationStore(5*time.Minute, 100)
			v := makeViolation("slow-query", 100)
			// Use zero cooldown so there's no suppression
			_, shouldAct := shortStore.RecordOrUpdate(v, 0)
			Expect(shouldAct).To(BeTrue())
			_, shouldAct = shortStore.RecordOrUpdate(v, 0)
			Expect(shouldAct).To(BeTrue())
		})

		It("tracks different rule+PID combinations independently", func() {
			v1 := makeViolation("rule-a", 100)
			v2 := makeViolation("rule-b", 100)
			v3 := makeViolation("rule-a", 200)

			r1, act1 := store.RecordOrUpdate(v1, 10*time.Minute)
			r2, act2 := store.RecordOrUpdate(v2, 10*time.Minute)
			r3, act3 := store.RecordOrUpdate(v3, 10*time.Minute)

			Expect(act1).To(BeTrue())
			Expect(act2).To(BeTrue())
			Expect(act3).To(BeTrue())
			Expect(r2).NotTo(Equal(r1))
			Expect(r3).NotTo(BeElementOf(r1, r2))
			Expect(store.Recent()).To(HaveLen(3))
		})

		It("enforces maxSize by evicting oldest violations", func() {
			smallStore := rules.NewViolationStore(5*time.Minute, 3)
			for i := 1; i <= 5; i++ {
				v := makeViolation("rule", i)
				smallStore.RecordOrUpdate(v, 0)
			}
			recent := smallStore.Recent()
			Expect(recent).To(HaveLen(3))
		})
	})

	Describe("MarkActive", func() {
		It("marks violations as inactive when PID disappears", func() {
			v := makeViolation("rule", 100)
			store.RecordOrUpdate(v, 0)

			store.MarkActive(live(200)) // PID 100 not present
			pids := store.ViolatedPIDs()
			Expect(pids).To(BeEmpty())
		})

		It("keeps violations active when PID is present", func() {
			v := makeViolation("rule", 100)
			store.RecordOrUpdate(v, 0)

			store.MarkActive(live(100))
			pids := store.ViolatedPIDs()
			Expect(pids).To(HaveKey(100))
		})

		It("appends a closed event when a violation becomes inactive", func() {
			v := makeViolation("rule", 100)
			store.RecordOrUpdate(v, 0)

			store.MarkActive(live()) // close it
			recent := store.Recent()
			Expect(recent).To(HaveLen(1))
			lastEvt := recent[0].LastEvent()
			Expect(lastEvt.Kind).To(Equal(rules.EventClosed))
			Expect(lastEvt.Message).To(Equal("target gone"))
		})
	})

	Describe("identity beyond the PID", func() {
		t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
		backend := func(_ int, start time.Time) client.BackendID { return client.BackendID{PID: 7, BackendStart: start} }
		violation := func(rule string, rt rules.ResourceType, target client.Target) rules.Violation {
			v := makeViolation(rule, target.Backend.PID)
			v.ResourceType = rt
			v.Target = target
			return v
		}
		queryLive := func(targets ...client.Target) rules.LiveSet {
			m := map[client.TargetKey]bool{}
			for _, t := range targets {
				m[t.Key()] = true
			}
			return rules.LiveSet{Queries: m, Transactions: map[client.TargetKey]bool{}, Locks: map[client.TargetKey]bool{}}
		}

		It("keeps one violation per backend start for the same PID, and closes only the old one", func() {
			oldT := client.QueryTarget(backend(7, t0), t0)
			newT := client.QueryTarget(backend(7, t0.Add(time.Hour)), t0)
			store.RecordOrUpdate(violation("r", rules.ResourceQuery, oldT), 0)
			store.RecordOrUpdate(violation("r", rules.ResourceQuery, newT), 0)
			Expect(store.Recent()).To(HaveLen(2))

			store.MarkActive(queryLive(newT)) // only the new backend is live
			recent := store.Recent()          // newest first
			Expect(recent[0].Active).To(BeTrue())
			Expect(recent[0].Target.Backend.BackendStart).To(Equal(t0.Add(time.Hour)))
			Expect(recent[1].Active).To(BeFalse())
			Expect(recent[1].LastEvent().Kind).To(Equal(rules.EventClosed))
		})

		It("applies cooldown per target, not per PID", func() {
			a := client.QueryTarget(backend(7, t0), t0)
			b := client.QueryTarget(backend(7, t0.Add(time.Hour)), t0)
			_, act := store.RecordOrUpdate(violation("r", rules.ResourceQuery, a), time.Hour)
			Expect(act).To(BeTrue())
			_, act = store.RecordOrUpdate(violation("r", rules.ResourceQuery, a), time.Hour)
			Expect(act).To(BeFalse())
			_, act = store.RecordOrUpdate(violation("r", rules.ResourceQuery, b), time.Hour)
			Expect(act).To(BeTrue())
		})

		It("keys transaction violations on xact_start", func() {
			id := backend(7, t0)
			first := client.TransactionTarget(id, t0.Add(time.Second))
			second := client.TransactionTarget(id, t0.Add(time.Minute))
			store.RecordOrUpdate(violation("r", rules.ResourceTransaction, first), 0)
			store.RecordOrUpdate(violation("r", rules.ResourceTransaction, first), 0)
			Expect(store.Recent()).To(HaveLen(1))
			store.RecordOrUpdate(violation("r", rules.ResourceTransaction, second), 0)
			Expect(store.Recent()).To(HaveLen(2))
		})

		It("keys query violations on query_start", func() {
			id := backend(7, t0)
			store.RecordOrUpdate(violation("r", rules.ResourceQuery, client.QueryTarget(id, t0)), 0)
			store.RecordOrUpdate(violation("r", rules.ResourceQuery, client.QueryTarget(id, t0.Add(time.Second))), 0)
			Expect(store.Recent()).To(HaveLen(2))
		})

		It("closes each violation against its own resource type's snapshot", func() {
			id := backend(7, t0)
			qT := client.QueryTarget(id, t0)
			xT := client.TransactionTarget(id, t0)
			lT := client.BackendTarget(id)
			store.RecordOrUpdate(violation("q", rules.ResourceQuery, qT), 0)
			store.RecordOrUpdate(violation("x", rules.ResourceTransaction, xT), 0)
			store.RecordOrUpdate(violation("l", rules.ResourceLock, lT), 0)

			// The backend is live as a query only; its transaction and lock are over.
			store.MarkActive(queryLive(qT))
			active := map[string]bool{}
			for _, v := range store.Recent() {
				active[v.RuleName] = v.Active
			}
			Expect(active).To(Equal(map[string]bool{"q": true, "x": false, "l": false}))
		})

		It("leaves a resource's violations alone when its fetch failed (nil set), and closes them for an empty one", func() {
			id := backend(7, t0)
			store.RecordOrUpdate(violation("x", rules.ResourceTransaction, client.TransactionTarget(id, t0)), 0)

			store.MarkActive(rules.LiveSet{Queries: map[client.TargetKey]bool{}, Locks: map[client.TargetKey]bool{}}) // Transactions nil
			Expect(store.Recent()[0].Active).To(BeTrue())

			store.MarkActive(rules.LiveSet{Transactions: map[client.TargetKey]bool{}})
			Expect(store.Recent()[0].Active).To(BeFalse())
		})
	})

	Describe("Recent", func() {
		It("returns violations in newest-first order", func() {
			for i := 1; i <= 3; i++ {
				v := makeViolation("rule", i)
				store.RecordOrUpdate(v, 0)
			}
			recent := store.Recent()
			Expect(recent).To(HaveLen(3))
			Expect(recent[0].Target.Backend.PID).To(Equal(3))
			Expect(recent[2].Target.Backend.PID).To(Equal(1))
		})

		It("returns empty slice when no violations exist", func() {
			recent := store.Recent()
			Expect(recent).To(BeEmpty())
		})
	})

	Describe("ViolatedPIDs", func() {
		It("returns only active violations", func() {
			v1 := makeViolation("rule", 100)
			v2 := makeViolation("rule", 200)
			store.RecordOrUpdate(v1, 0)
			store.RecordOrUpdate(v2, 0)

			store.MarkActive(live(100)) // 200 goes inactive
			pids := store.ViolatedPIDs()
			Expect(pids).To(HaveLen(1))
			Expect(pids).To(HaveKey(100))
		})
	})
})

var _ = Describe("Violation", func() {
	Describe("LastEvent", func() {
		It("returns the most recent event", func() {
			v := rules.Violation{
				Events: []rules.ViolationEvent{
					{Kind: rules.EventDetected, Message: "first"},
					{Kind: rules.EventAction, Message: "second"},
				},
			}
			Expect(v.LastEvent().Message).To(Equal("second"))
		})

		It("returns a zero event when empty", func() {
			v := rules.Violation{}
			Expect(v.LastEvent()).To(Equal(rules.ViolationEvent{}))
		})
	})

	Describe("CreatedAt", func() {
		It("returns the time of the first event", func() {
			t := time.Now()
			v := rules.Violation{
				Events: []rules.ViolationEvent{
					{Time: t, Kind: rules.EventDetected},
					{Time: t.Add(time.Second), Kind: rules.EventAction},
				},
			}
			Expect(v.CreatedAt()).To(Equal(t))
		})

		It("returns zero time when no events", func() {
			v := rules.Violation{}
			Expect(v.CreatedAt()).To(Equal(time.Time{}))
		})
	})
})
