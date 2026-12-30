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

// scriptedAction records every attempt and fails the PIDs listed in errs.
type scriptedAction struct {
	name string
	mu   sync.Mutex
	errs map[int]error
	pids []int
}

func (a *scriptedAction) Name() string { return a.name }

func (a *scriptedAction) Execute(_ context.Context, _ client.Source, t client.Target) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pids = append(a.pids, t.Backend.PID)
	return a.errs[t.Backend.PID]
}

func (a *scriptedAction) attempted() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]int(nil), a.pids...)
}

var _ = Describe("Safety fairness and signal-time outcomes", func() {
	var (
		ctx    = context.Background()
		dir    *fakeDirectory
		action *scriptedAction
	)

	BeforeEach(func() {
		dir = &fakeDirectory{roles: roleList, own: map[int]bool{}}
	})

	build := func(cfg rules.RuleConfig, safety rules.Safety, errs map[int]error, extra ...rules.Option) *rules.Engine {
		GinkgoHelper()
		cfg.Name, cfg.Resource, cfg.When, cfg.Action = "r", "query", "true", "terminate"
		rule := compile(cfg, false)
		action = &scriptedAction{name: "terminate", errs: errs}
		rule.Action = action
		opts := append([]rules.Option{rules.WithSafety(safety), rules.WithDirectory(dir)}, extra...)
		return rules.NewEngine([]rules.Rule{rule}, nil, opts...)
	}

	Describe("rotation under the per-tick cap", func() {
		It("rotates attempts across targets whose action never ends them", func() {
			engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1}, nil)
			for range 6 {
				engine.Evaluate(ctx, clientSnap(1, 2, 3))
			}
			Expect(action.attempted()).To(Equal([]int{1, 2, 3, 1, 2, 3}))
		})

		It("lets a newer target in ahead of one that was just attempted", func() {
			engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1}, nil)
			engine.Evaluate(ctx, clientSnap(1))
			engine.Evaluate(ctx, clientSnap(1, 2))
			Expect(action.attempted()).To(Equal([]int{1, 2}))
		})

		It("rotates under the per-minute cap too", func() {
			now := time.Now()
			engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerMinute: 1}, nil,
				rules.WithClock(func() time.Time { return now }))
			for range 3 {
				engine.Evaluate(ctx, clientSnap(1, 2))
				now = now.Add(61 * time.Second)
			}
			Expect(action.attempted()).To(Equal([]int{1, 2, 1}))
		})
	})

	Describe("what counts against the caps", func() {
		DescribeTable("an outcome that signaled nothing is free",
			func(err error) {
				engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1, MaxActionsPerMinute: 1},
					map[int]error{1: err, 2: err})
				engine.Evaluate(ctx, clientSnap(1, 2, 3))
				Expect(action.attempted()).To(Equal([]int{1, 2, 3}))
				Expect(eventMessages(violationFor(engine, 3), rules.EventSent)).To(HaveLen(1))
			},
			Entry("target gone", client.ErrBackendGone),
			Entry("identity unknown", client.ErrIdentityUnknown),
			Entry("refused by the guard at signal time", &client.GuardedError{PID: 1, Reason: "superuser"}),
		)

		It("still counts any other failure", func() {
			engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1}, map[int]error{1: errors.New("boom")})
			engine.Evaluate(ctx, clientSnap(1, 2))
			Expect(action.attempted()).To(Equal([]int{1}))
		})
	})

	Describe("a block does not consume the cooldown", func() {
		It("acts once the role lookup recovers, within a long cooldown", func() {
			dir.err = errors.New("down")
			engine := build(rules.RuleConfig{Cooldown: "1h"}, rules.DefaultSafety(), nil)

			engine.Evaluate(ctx, clientSnap(1))
			Expect(action.attempted()).To(BeEmpty())
			Expect(violationFor(engine, 1).LastEvent().Message).To(ContainSubstring("guard role_lookup"))

			dir.err = nil
			engine.Evaluate(ctx, clientSnap(1))
			Expect(action.attempted()).To(Equal([]int{1}))
		})

		It("keeps the cooldown after an action really ran", func() {
			engine := build(rules.RuleConfig{Cooldown: "1h"}, rules.DefaultSafety(), nil)
			engine.Evaluate(ctx, clientSnap(1))
			engine.Evaluate(ctx, clientSnap(1))
			Expect(action.attempted()).To(Equal([]int{1}))
		})
	})

	Describe("skipped events", func() {
		It("records a cap skip again after the action ran in between", func() {
			engine := build(rules.RuleConfig{}, rules.Safety{MaxActionsPerTick: 1}, nil)
			engine.Evaluate(ctx, clientSnap(1, 2)) // 1 runs, 2 capped
			engine.Evaluate(ctx, clientSnap(1, 2)) // 2 runs, 1 capped
			engine.Evaluate(ctx, clientSnap(1, 2)) // 1 runs, 2 capped again
			v := violationFor(engine, 2)
			Expect(eventKinds(v)).To(Equal([]rules.EventKind{
				rules.EventDetected, rules.EventSkipped,
				rules.EventAction, rules.EventSent,
				rules.EventSkipped,
			}))
		})

		It("does not repeat an identical skip while nothing else happened", func() {
			dir.err = errors.New("down")
			engine := build(rules.RuleConfig{}, rules.DefaultSafety(), nil)
			for range 3 {
				engine.Evaluate(ctx, clientSnap(1))
			}
			Expect(eventKinds(violationFor(engine, 1))).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventSkipped}))
		})
	})

	Describe("a refusal by the database at signal time", func() {
		It("records the guard, releases the cooldown and is retried", func() {
			engine := build(rules.RuleConfig{Cooldown: "1h"}, rules.DefaultSafety(),
				map[int]error{1: &client.GuardedError{PID: 1, Reason: "superuser"}})
			engine.Evaluate(ctx, clientSnap(1))
			engine.Evaluate(ctx, clientSnap(1))
			Expect(action.attempted()).To(Equal([]int{1, 1}))
			v := violationFor(engine, 1)
			Expect(eventMessages(v, rules.EventSkipped)).To(HaveLen(2))
			Expect(v.LastEvent().Message).To(HavePrefix("action skipped: blocked by guard protect.superusers: "))
			Expect(eventMessages(v, rules.EventSent)).To(BeEmpty())
		})

		DescribeTable("names the guard for each reason",
			func(reason, guard string) {
				engine := build(rules.RuleConfig{}, rules.DefaultSafety(),
					map[int]error{1: &client.GuardedError{PID: 1, Reason: reason}})
				engine.Evaluate(ctx, clientSnap(1))
				Expect(violationFor(engine, 1).LastEvent().Message).To(HavePrefix("action skipped: blocked by guard " + guard + ": "))
			},
			Entry("backend_type", "backend_type", "backend_type"),
			Entry("superuser", "superuser", "protect.superusers"),
			Entry("replication", "replication", "protect.replication"),
			Entry("role_unknown", "role_unknown", "role_lookup"),
		)
	})

	It("rejects glob characters in protect.users, which are matched exactly", func() {
		for _, u := range []string{"app_*", "a?b", "a[bc]"} {
			_, err := rules.NewSafety(&rules.ProtectConfig{Users: []string{u}}, nil, nil)
			Expect(err).To(MatchError(ContainSubstring("protect.users")), u)
		}
	})
})
