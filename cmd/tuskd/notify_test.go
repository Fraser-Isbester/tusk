package main

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

type planRecorder struct {
	mu      sync.Mutex
	plans   []notify.Plan
	onApply func() // runs inside Apply, to observe the engine at that moment
}

func (p *planRecorder) Apply(plan notify.Plan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.plans = append(p.plans, plan)
	if p.onApply != nil {
		p.onApply()
	}
}

func (p *planRecorder) last() (notify.Plan, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.plans) == 0 {
		return notify.Plan{}, false
	}
	return p.plans[len(p.plans)-1], true
}

var _ = Describe("reloader and notifiers", func() {
	const hookURL = "https://hooks.example.com/services/SECRET-IN-PATH"

	var (
		cfgPath string
		engine  *rules.Engine
		applied *planRecorder
		rl      *reloader
		env     map[string]string
	)

	cfgYAML := func(notifiers, notify string) string {
		return "default_profile: p\nprofiles:\n  p:\n    url: \"postgres://u@h/db\"\n" + notifiers + `    rules:
      - name: slow-query
        resource: query
        when: "duration > duration('1s')"
        action: cancel
` + notify
	}
	const goodNotifiers = `    notifiers:
      oncall:
        type: slack
        url_env: HOOK
`
	ruleNames := func() []string {
		var names []string //nolint:prealloc // test helper
		for _, r := range engine.Rules() {
			names = append(names, r.Name)
		}
		return names
	}
	write := func(s string) { Expect(os.WriteFile(cfgPath, []byte(s), 0o600)).To(Succeed()) }

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		Expect(os.MkdirAll(filepath.Join(home, ".config", "tusk"), 0o700)).To(Succeed())
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
		env = map[string]string{"HOOK": hookURL}
		write(cfgYAML(goodNotifiers, "        notify: [oncall]\n"))

		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile("p")
		Expect(err).NotTo(HaveOccurred())
		built, err := rules.BuildRules(p.Rules, false)
		Expect(err).NotTo(HaveOccurred())
		engine = rules.NewEngine(built, nil, rules.WithRetention(time.Minute, 100))
		applied = &planRecorder{}
		rl = &reloader{
			load: config.Load, profile: "p", engine: engine, conn: connectionOf(p), notifier: applied,
			notifyEnv: notify.Env{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }},
		}
	})

	It("loads notifiers and per-rule notify lists from the config file", func() {
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile("p")
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Notifiers).To(HaveKey("oncall"))
		Expect(p.Notifiers["oncall"].Type).To(Equal("slack"))
		Expect(p.Rules[0].Notify).To(Equal([]string{"oncall"}))
	})

	It("applies the re-read notifier plan together with the rules", func() {
		write(cfgYAML(`    notifiers:
      pager:
        type: webhook
        url: https://pager.example.com/hook
`, "        notify: [pager]\n"))
		Expect(rl.Reload()).To(Succeed())

		plan, ok := applied.last()
		Expect(ok).To(BeTrue())
		Expect(plan.Profile).To(Equal("p"))
		Expect(plan.Specs).To(HaveLen(1))
		Expect(plan.Specs[0].Name).To(Equal("pager"))
		Expect(plan.Routes).To(Equal(map[string][]string{"slow-query": {"pager"}}))
	})

	It("installs the new routes before the new rules, so a new rule's first events are routed", func() {
		var rulesAtApply []string
		applied.onApply = func() {
			for _, r := range engine.Rules() {
				rulesAtApply = append(rulesAtApply, r.Name)
			}
		}
		write(cfgYAML(goodNotifiers, "        notify: [oncall]\n") + `      - name: brand-new
        resource: query
        when: "duration > duration('9s')"
        action: log
        notify: [oncall]
`)
		Expect(rl.Reload()).To(Succeed())

		Expect(rulesAtApply).To(Equal([]string{"slow-query"}), "routes must already be in place while the old rules still run")
		Expect(ruleNames()).To(Equal([]string{"slow-query", "brand-new"}))
		plan, _ := applied.last()
		Expect(plan.Routes).To(HaveKey("brand-new"))
	})

	It("re-reads url_env on reload", func() {
		env["HOOK"] = "https://hooks.example.com/services/ROTATED"
		Expect(rl.Reload()).To(Succeed())
		_, ok := applied.last()
		Expect(ok).To(BeTrue())
	})

	DescribeTable("keeps the old rules and old notifiers on a bad notifier edit",
		func(content string, wantErr string) {
			before := engine.Rules()[0].Expression
			write(content)
			err := rl.Reload()
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(err.Error()).NotTo(ContainSubstring("SECRET-IN-PATH"))
			Expect(applied.plans).To(BeEmpty())
			Expect(engine.Rules()[0].Expression).To(Equal(before))
		},
		Entry("undefined notifier reference", cfgYAML(goodNotifiers, "        notify: [nope]\n"),
			`rule "slow-query": notify references undefined notifier "nope"`),
		Entry("unknown notifier type", cfgYAML("    notifiers:\n      oncall:\n        type: sms\n        url: https://x.example.com\n", ""),
			`unknown type "sms"`),
		Entry("both url and url_env", cfgYAML("    notifiers:\n      oncall:\n        type: slack\n        url: https://x.example.com\n        url_env: HOOK\n", ""),
			"exactly one of url and url_env"),
		Entry("unset env var", cfgYAML("    notifiers:\n      oncall:\n        type: slack\n        url_env: MISSING\n", ""),
			"url_env MISSING is not set"),
		Entry("plain http", cfgYAML("    notifiers:\n      oncall:\n        type: slack\n        url: http://remote.example.com/SECRET-IN-PATH\n", ""),
			"must use https"),
		Entry("unknown event", cfgYAML("    notifiers:\n      oncall:\n        type: slack\n        url: https://x.example.com\n        on: [boom]\n", ""),
			`unknown event "boom"`),
	)

	It("mentions the profile and notifier in a failed reload, never the URL", func() {
		write(cfgYAML("    notifiers:\n      oncall:\n        type: slack\n        url_env: MISSING\n", ""))
		err := rl.Reload()
		Expect(err).To(MatchError(And(ContainSubstring(`profile "p"`), ContainSubstring(`notifier "oncall"`))))
	})
})

var _ = Describe("notification metrics", func() {
	It("exports delivery counts and queue length per notifier, starting at zero", func() {
		tel := newTelemetry(time.Now, time.Second)
		tel.Added("oncall")
		tel.Count("oncall", notify.ResultDelivered)
		tel.Count("oncall", notify.ResultDelivered)
		tel.Count("oncall", notify.ResultSuppressed)
		tel.QueueLength("oncall", 4)

		out := scrape(tel)
		Expect(out).To(sample(`tuskd_notifications_total{notifier="oncall",result="delivered"}`, "2"))
		Expect(out).To(sample(`tuskd_notifications_total{notifier="oncall",result="suppressed"}`, "1"))
		Expect(out).To(sample(`tuskd_notifications_total{notifier="oncall",result="failed"}`, "0"))
		Expect(out).To(sample(`tuskd_notifications_total{notifier="oncall",result="dropped"}`, "0"))
		Expect(out).To(sample(`tuskd_notification_queue_length{notifier="oncall"}`, "4"))
	})
})
