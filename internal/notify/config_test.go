package notify_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("NewPlan validation", func() {
	slack := func(mut func(*notify.Config)) map[string]notify.Config {
		c := notify.Config{Type: "slack", URL: "https://hooks.example.com/services/SECRET-PATH"}
		if mut != nil {
			mut(&c)
		}
		return map[string]notify.Config{"oncall": c}
	}
	plan := func(cfgs map[string]notify.Config, vars map[string]string) error {
		_, err := notify.NewPlan("prod", cfgs, nil, env(vars))
		return err
	}

	It("accepts a minimal valid notifier and applies defaults", func() {
		p, err := notify.NewPlan("prod", slack(nil), routeTo("r", "oncall", "oncall"), env(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Specs).To(HaveLen(1))
		s := p.Specs[0]
		Expect(s.On).To(Equal(map[string]bool{"sent": true, "error": true}))
		Expect(s.Dedupe).To(Equal(60 * time.Second))
		Expect(s.MinInterval).To(BeZero())
		Expect(p.Routes).To(Equal(map[string][]string{"r": {"oncall"}}), "duplicate references collapse")
	})

	It("parses the documented YAML, including durations", func() {
		var cfgs map[string]notify.Config
		Expect(yaml.Unmarshal([]byte(`
oncall:
  type: slack
  url_env: HOOK
  on: [dry_run, closed]
  timeout: 2s
  min_interval: 10s
  dedupe: 0s
`), &cfgs)).To(Succeed())
		p, err := notify.NewPlan("prod", cfgs, nil, env(map[string]string{"HOOK": "https://hooks.example.com/x"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Specs[0].On).To(Equal(map[string]bool{"dry_run": true, "closed": true}))
		Expect(p.Specs[0].MinInterval).To(Equal(10 * time.Second))
		Expect(p.Specs[0].Dedupe).To(BeZero(), "explicit 0 disables dedupe")
	})

	DescribeTable("rejects",
		func(cfgs map[string]notify.Config, vars map[string]string, contains ...string) {
			err := plan(cfgs, vars)
			Expect(err).To(HaveOccurred())
			for _, c := range contains {
				Expect(err.Error()).To(ContainSubstring(c))
			}
			Expect(err.Error()).NotTo(ContainSubstring("SECRET"), "errors must not echo URLs or secrets")
		},
		Entry("unknown type", slack(func(c *notify.Config) { c.Type = "pagerduty" }), nil,
			`profile "prod"`, `notifier "oncall"`, `unknown type "pagerduty"`),
		Entry("neither url nor url_env", slack(func(c *notify.Config) { c.URL = "" }), nil,
			`notifier "oncall"`, "exactly one of url and url_env"),
		Entry("both url and url_env", slack(func(c *notify.Config) { c.URLEnv = "HOOK" }), map[string]string{"HOOK": "https://h.example.com/x"},
			"exactly one of url and url_env"),
		Entry("unset url_env", slack(func(c *notify.Config) { c.URL, c.URLEnv = "", "NO_SUCH_VAR" }), nil,
			`notifier "oncall"`, "url_env NO_SUCH_VAR is not set"),
		Entry("empty url_env value", slack(func(c *notify.Config) { c.URL, c.URLEnv = "", "HOOK" }), map[string]string{"HOOK": ""},
			"url_env HOOK is not set"),
		Entry("non-http scheme", slack(func(c *notify.Config) { c.URL = "ftp://hooks.example.com/SECRET" }), nil,
			"scheme must be http or https"),
		Entry("plain http to a remote host", slack(func(c *notify.Config) { c.URL = "http://hooks.example.com/SECRET" }), nil,
			"must use https"),
		Entry("unparseable url", slack(func(c *notify.Config) { c.URL = "https://exa mple.com/SECRET%zz" }), nil,
			"not a valid absolute URL"),
		Entry("url without host", slack(func(c *notify.Config) { c.URL = "/SECRET" }), nil, "not a valid absolute URL"),
		Entry("unknown event", slack(func(c *notify.Config) { c.On = []string{"sent", "exploded"} }), nil,
			`unknown event "exploded"`),
		Entry("unset header variable", slack(func(c *notify.Config) {
			c.Headers = map[string]string{"Authorization": "Bearer ${NOPE}"}
		}), nil, `header "Authorization"`, "NOPE"),
		Entry("bad header name", slack(func(c *notify.Config) { c.Headers = map[string]string{"Bad Name": "x"} }), nil, "header name"),
		Entry("negative timeout", slack(func(c *notify.Config) { c.Timeout = -time.Second }), nil, "timeout"),
		Entry("negative min_interval", slack(func(c *notify.Config) { c.MinInterval = -time.Second }), nil, "min_interval"),
	)

	It("allows loopback http and allow_insecure", func() {
		for _, u := range []string{"http://localhost:8080/x", "http://127.0.0.1:1/x", "http://[::1]:1/x"} {
			Expect(plan(slack(func(c *notify.Config) { c.URL = u }), nil)).To(Succeed(), u)
		}
		Expect(plan(slack(func(c *notify.Config) { c.URL = "http://hooks.internal/x"; c.AllowInsecure = true }), nil)).To(Succeed())
	})

	It("rejects a url_env value that is invalid without echoing it", func() {
		err := plan(slack(func(c *notify.Config) { c.URL, c.URLEnv = "", "HOOK" }),
			map[string]string{"HOOK": "http://remote.example.com/SECRET-TOKEN"})
		Expect(err).To(MatchError(ContainSubstring("must use https")))
		Expect(err.Error()).NotTo(ContainSubstring("SECRET-TOKEN"))
	})

	It("rejects a rule that references an undefined notifier, naming profile and rule", func() {
		_, err := notify.NewPlan("prod", slack(nil), []rules.RuleConfig{{Name: "kill", Notify: []string{"oncal"}}}, env(nil))
		Expect(err).To(MatchError(And(
			ContainSubstring(`profile "prod"`), ContainSubstring(`rule "kill"`), ContainSubstring(`undefined notifier "oncal"`))))
	})

	It("reports every problem at once", func() {
		cfgs := map[string]notify.Config{
			"a": {Type: "nope", URL: "https://x.example.com"},
			"b": {Type: "slack"},
		}
		err := plan(cfgs, nil)
		Expect(err).To(MatchError(And(ContainSubstring(`notifier "a"`), ContainSubstring(`notifier "b"`))))
	})

	It("expands ${VAR} in headers from the environment", func() {
		rcv := newReceiver(200)
		cfgs := map[string]notify.Config{"w": {
			Type: "webhook", URL: rcv.URL + "/hook",
			Headers: map[string]string{"Authorization": "Bearer ${TOK}", "X-Plain": "$5 ${TOK}"},
		}}
		p := mustPlan(cfgs, nil, env(map[string]string{"TOK": "abc123"}))
		Expect(p.Specs[0].Notifier.Notify(context.Background(), notify.Message{})).To(Succeed())
		h := rcv.Requests()[0].Header
		Expect(h.Get("Authorization")).To(Equal("Bearer abc123"))
		Expect(h.Get("X-Plain")).To(Equal("$5 abc123"), "a bare $ is left alone")
	})
})

var _ = Describe("EventName", func() {
	DescribeTable("classifies events like the action metrics do",
		func(kind rules.EventKind, dryRun, manual bool, want string) {
			v := rules.Violation{DryRun: dryRun}
			Expect(notify.EventName(v, rules.ViolationEvent{Kind: kind, Manual: manual})).To(Equal(want))
		},
		Entry("detected", rules.EventDetected, false, false, "detected"),
		Entry("closed", rules.EventClosed, false, false, "closed"),
		Entry("sent", rules.EventSent, false, false, "sent"),
		Entry("error", rules.EventError, false, false, "error"),
		Entry("action on a live rule is not itself delivered", rules.EventAction, false, false, ""),
		Entry("action on a dry-run rule is the dry run", rules.EventAction, true, false, "dry_run"),
		Entry("manual action on a dry-run rule really executes", rules.EventAction, true, true, ""),
		Entry("cooldown marker", rules.EventCooldown, false, false, ""),
	)
})
