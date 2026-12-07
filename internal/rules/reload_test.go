package rules_test

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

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
		return rules.Snapshot{Queries: []db.Query{clientQuery(pid, "app_user", "web")}}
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

	It("never lets a tick see new rules with old safety or the reverse", func() {
		// Old pair: rule "a", nothing protected. New pair: rule "b",
		// app_user protected. Any signal from rule "b" would be a torn pair,
		// and so would any signal after Reload returned.
		engine := rules.NewEngine([]rules.Rule{ruleWith("a")}, nil,
			rules.WithSafety(rules.Safety{}), rules.WithDirectory(dir))

		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer GinkgoRecover()
			defer wg.Done()
			for pid := 1; ; pid++ {
				select {
				case <-stop:
					return
				default:
				}
				engine.Evaluate(ctx, userSnap(pid))
			}
		}()
		Eventually(action.attempted).ShouldNot(BeEmpty()) // ticks run under the old pair
		engine.Reload([]rules.Rule{ruleWith("b")}, rules.Safety{Users: []string{"app_user"}})
		after := len(action.attempted())
		// Let several more ticks run under the new pair.
		Consistently(func() int { return len(engine.RecentViolations()) }, 20*time.Millisecond).Should(BeNumerically(">", 0))
		close(stop)
		wg.Wait()

		Expect(action.attempted()).To(HaveLen(after), "a signal went out after the swap although app_user is protected")
		for _, v := range engine.RecentViolations() {
			if v.RuleName == "b" {
				Expect(eventKinds(v)).NotTo(ContainElement(rules.EventSent))
			}
		}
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
