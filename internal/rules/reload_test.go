package rules_test

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// blockingAction records like scriptedAction but its first Execute announces
// itself and waits for release.
type blockingAction struct {
	scriptedAction
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (a *blockingAction) Execute(ctx context.Context, d client.Source, t client.Target) error {
	a.once.Do(func() {
		close(a.entered)
		<-a.release
	})
	return a.scriptedAction.Execute(ctx, d, t)
}

var _ = Describe("Engine.Reload", func() {
	var (
		ctx    = context.Background()
		dir    *fakeDirectory
		action *scriptedAction
	)

	BeforeEach(func() {
		dir = &fakeDirectory{roles: roleList, own: map[int]bool{}}
		action = &scriptedAction{name: "terminate"}
	})

	ruleWith := func(name string) rules.Rule {
		GinkgoHelper()
		r := compile(rules.RuleConfig{Name: name, Resource: "query", When: "true", Action: "terminate"}, false)
		r.Action = action
		return r
	}
	userSnap := func(pid int) rules.Snapshot {
		return rules.Snapshot{Queries: []client.Query{clientQuery(pid, "app_user", "web")}}
	}

	It("applies a safety that protects a role, and skips actions against it", func() {
		engine := rules.NewEngine([]rules.Rule{ruleWith("r")}, nil,
			rules.WithSafety(rules.Safety{}), rules.WithDirectory(dir))

		engine.Evaluate(ctx, userSnap(1))
		Expect(action.attempted()).To(Equal([]int{1}))

		engine.Reload([]rules.Rule{ruleWith("r")}, rules.Safety{Users: []string{"app_user"}})
		Expect(engine.Safety().Users).To(Equal([]string{"app_user"}))
		engine.Evaluate(ctx, userSnap(2))

		Expect(action.attempted()).To(Equal([]int{1}))
		Expect(violationFor(engine, 2).LastEvent().Message).To(HavePrefix("action skipped: blocked by guard protect.users"))
	})

	It("loosens as well as tightens", func() {
		engine := rules.NewEngine([]rules.Rule{ruleWith("r")}, nil,
			rules.WithSafety(rules.Safety{Users: []string{"app_user"}}), rules.WithDirectory(dir))
		engine.Evaluate(ctx, userSnap(1))
		Expect(action.attempted()).To(BeEmpty())

		engine.Reload([]rules.Rule{ruleWith("r")}, rules.Safety{})
		engine.Evaluate(ctx, userSnap(2))
		Expect(action.attempted()).To(Equal([]int{2}))
	})

	It("finishes a running tick under the old pair and runs the next under the new", func() {
		// The first action of the tick blocks. Reload must wait for the tick,
		// the tick's remaining actions must still run under the old caps and
		// guards, and the next tick must use the new rules and limits.
		blocker := &blockingAction{scriptedAction: scriptedAction{name: "terminate"}, entered: make(chan struct{}), release: make(chan struct{})}
		action = &blocker.scriptedAction
		mk := func(name string) rules.Rule {
			r := compile(rules.RuleConfig{Name: name, Resource: "query", When: "true", Action: "terminate"}, false)
			r.Action = blocker
			return r
		}
		engine := rules.NewEngine([]rules.Rule{mk("a")}, nil,
			rules.WithSafety(rules.Safety{}), rules.WithDirectory(dir))

		tickDone := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(tickDone)
			engine.Evaluate(ctx, clientSnap(1, 2, 3))
		}()
		Eventually(blocker.entered).Should(BeClosed())

		waiting := make(chan struct{})
		reloadDone := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(reloadDone)
			engine.ReloadNotifying([]rules.Rule{mk("b")},
				rules.Safety{Users: []string{"app_user"}, MaxActionsPerTick: 1}, func() { close(waiting) })
		}()
		Eventually(waiting).Should(BeClosed(), "Reload must report that it is waiting for the tick")
		Consistently(reloadDone, 100*time.Millisecond).ShouldNot(BeClosed(), "Reload returned while a tick was running")
		Expect(engine.Safety()).To(Equal(rules.Safety{}), "the new limits must not be visible mid-tick")

		close(blocker.release)
		Eventually(tickDone).Should(BeClosed())
		Eventually(reloadDone).Should(BeClosed())
		Expect(action.attempted()).To(Equal([]int{1, 2, 3}), "the rest of the tick runs under the old caps")
		for _, v := range engine.RecentViolations() {
			Expect(v.RuleName).To(Equal("a"))
		}

		engine.Evaluate(ctx, clientSnap(4))
		Expect(action.attempted()).To(Equal([]int{1, 2, 3}), "the next tick runs under the new guards")
		v := violationFor(engine, 4)
		Expect(v.RuleName).To(Equal("b"))
		Expect(v.LastEvent().Message).To(HavePrefix("action skipped: blocked by guard protect.users"))
	})

	It("keeps the per-minute budget across a swap", func() {
		now := time.Now()
		engine := rules.NewEngine([]rules.Rule{ruleWith("r")}, nil,
			rules.WithSafety(rules.Safety{}), rules.WithDirectory(dir),
			rules.WithClock(func() time.Time { return now }))

		engine.Evaluate(ctx, clientSnap(1, 2))
		Expect(action.attempted()).To(Equal([]int{1, 2}))

		engine.Reload([]rules.Rule{ruleWith("r")}, rules.Safety{MaxActionsPerMinute: 2})
		engine.Evaluate(ctx, clientSnap(3))
		Expect(action.attempted()).To(Equal([]int{1, 2}), "the two actions already taken still count")
		Expect(violationFor(engine, 3).LastEvent().Message).To(ContainSubstring("max_actions_per_minute"))

		now = now.Add(time.Minute + time.Second)
		engine.Evaluate(ctx, clientSnap(3))
		Expect(action.attempted()).To(Equal([]int{1, 2, 3}))
	})
})
