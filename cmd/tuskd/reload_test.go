package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// blockingAction is a signal action whose first Execute announces itself and
// waits for release, to hold an evaluation tick open.
type blockingAction struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (a *blockingAction) Name() string { return "terminate" }

func (a *blockingAction) Execute(context.Context, client.Source, client.Target) error {
	a.once.Do(func() {
		close(a.entered)
		<-a.release
	})
	return nil
}

const secretPassword = "hunter2-s3cret"

func profileYAML(url, rulesYAML string) string {
	return "default_profile: p\nprofiles:\n  p:\n    url: \"" + url + "\"\n" + rulesYAML
}

const baseRules = `    rules:
      - name: slow-query
        resource: query
        when: "duration > duration('1s')"
        action: cancel
        dry_run: true
      - name: long-tx
        resource: transaction
        when: "xact_duration > duration('30s')"
        action: log
`

var _ = Describe("reloader", func() {
	var (
		cfgPath string
		engine  *rules.Engine
		rl      *reloader
		logs    *syncBuffer
	)

	writeConfig := func(s string) {
		Expect(os.WriteFile(cfgPath, []byte(s), 0o600)).To(Succeed())
	}
	ruleNames := func() []string {
		rs := engine.Rules()
		names := make([]string, 0, len(rs))
		for _, r := range rs {
			names = append(names, r.Name)
		}
		return names
	}
	newReloader := func(profile string, reopen func() error) *reloader {
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		p, err := cfg.ResolveProfile(profile)
		Expect(err).NotTo(HaveOccurred())
		built, err := rules.BuildRules(p.Rules, p.Readonly)
		Expect(err).NotTo(HaveOccurred())
		engine = rules.NewEngine(built, nil, rules.WithRetention(5*time.Minute, 100))
		return &reloader{load: config.Load, profile: resolvedProfileName(cfg, profile), engine: engine, reopenAudit: reopen, conn: connectionOf(p), readonly: p.Readonly}
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		Expect(os.MkdirAll(filepath.Join(home, ".config", "tusk"), 0o700)).To(Succeed())
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")

		logs = &syncBuffer{}
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
		DeferCleanup(func() { slog.SetDefault(old) })

		writeConfig(profileYAML("postgres://u:"+secretPassword+"@h/db", baseRules))
		rl = newReloader("p", nil)
	})

	It("swaps in the new rules and logs a summary of what changed", func() {
		writeConfig(profileYAML("postgres://u:"+secretPassword+"@h/db", `    rules:
      - name: slow-query
        resource: query
        when: "duration > duration('5s')"
        action: cancel
        dry_run: true
      - name: fresh
        resource: lock
        when: "wait_duration > duration('1s')"
        action: log
`))
		Expect(rl.Reload()).To(Succeed())

		Expect(ruleNames()).To(Equal([]string{"slow-query", "fresh"}))
		Expect(engine.Rules()[0].Expression).To(Equal("duration > duration('5s')"))
		out := logs.String()
		Expect(out).To(ContainSubstring(`msg="config reloaded"`))
		Expect(out).To(ContainSubstring("rules_before=2"))
		Expect(out).To(ContainSubstring("rules_after=2"))
		Expect(out).To(ContainSubstring("added=fresh"))
		Expect(out).To(ContainSubstring("removed=long-tx"))
		Expect(out).To(ContainSubstring("changed=slow-query"))
		Expect(out).NotTo(ContainSubstring("restart"))
	})

	It("stays on the profile it started with when default_profile changes", func() {
		writeConfig(profileYAML("postgres://u:pw@db/x", baseRules))
		rl = newReloader("", nil)

		writeConfig("default_profile: q\nprofiles:\n  p:\n    url: \"postgres://u:pw@db/x\"\n" + baseRules +
			"  q:\n    url: \"postgres://u:pw@db/x\"\n    rules:\n      - name: other\n        resource: query\n        when: \"true\"\n        action: terminate\n")
		Expect(rl.Reload()).To(Succeed())
		Expect(ruleNames()).To(ConsistOf("slow-query", "long-tx"))
	})

	It("treats cooldown, dry-run, action and enabled changes as changes", func() {
		writeConfig(profileYAML("postgres://u:"+secretPassword+"@h/db", `    rules:
      - name: slow-query
        resource: query
        when: "duration > duration('1s')"
        action: cancel
        dry_run: true
        cooldown: 1m
      - name: long-tx
        resource: transaction
        when: "xact_duration > duration('30s')"
        action: terminate
        enabled: false
`))
		Expect(rl.Reload()).To(Succeed())
		Expect(logs.String()).To(ContainSubstring("changed=long-tx,slow-query"))
	})

	It("reports unchanged rules as no change", func() {
		Expect(rl.Reload()).To(Succeed())
		out := logs.String()
		Expect(out).To(ContainSubstring(`added=""`))
		Expect(out).To(ContainSubstring(`removed=""`))
		Expect(out).To(ContainSubstring(`changed=""`))
	})

	DescribeTable("keeps the old rules and errors on a bad edit",
		func(content string, wantErr string) {
			writeConfig(content)
			err := rl.Reload()
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(ruleNames()).To(Equal([]string{"slow-query", "long-tx"}))
			Expect(logs.String()).To(ContainSubstring("level=ERROR"))
			Expect(logs.String()).To(ContainSubstring("keeping previous rules"))
		},
		Entry("invalid YAML", "profiles: [unterminated\n  - {", "loading config"),
		Entry("unknown profile", "profiles:\n  other:\n    url: x\n", "resolving profile"),
		Entry("CEL compile error", profileYAML("x", `    rules:
      - name: broken
        resource: query
        when: "duration >"
        action: log
`), "compiling rules"),
		Entry("unknown action", profileYAML("x", `    rules:
      - name: broken
        resource: query
        when: "true"
        action: explode
`), "compiling rules"),
		Entry("zero rules", profileYAML("x", ""), "no rules"),
	)

	It("keeps the old rules when a later rule fails to compile", func() {
		writeConfig(profileYAML("x", `    rules:
      - name: ok
        resource: query
        when: "true"
        action: log
      - name: bad
        resource: query
        when: "nope"
        action: log
`))
		Expect(rl.Reload()).To(HaveOccurred())
		Expect(ruleNames()).To(Equal([]string{"slow-query", "long-tx"}))
	})

	It("warns when connection settings changed, applies rules, and leaks no values", func() {
		const newSecret = "another-s3cret"
		writeConfig(profileYAML("postgres://u:"+newSecret+"@other/db", strings.Replace(baseRules, "1s", "9s", 1)))
		Expect(rl.Reload()).To(Succeed())

		out := logs.String()
		Expect(out).To(ContainSubstring("level=WARN"))
		Expect(out).To(ContainSubstring("restart"))
		Expect(out).To(ContainSubstring("changed=slow-query"))
		for _, s := range []string{secretPassword, newSecret, "other/db", "postgres://"} {
			Expect(out).NotTo(ContainSubstring(s))
		}
	})

	It("does not warn when only rules changed", func() {
		writeConfig(profileYAML("postgres://u:"+secretPassword+"@h/db", strings.Replace(baseRules, "1s", "9s", 1)))
		Expect(rl.Reload()).To(Succeed())
		Expect(logs.String()).NotTo(ContainSubstring("level=WARN"))
	})

	It("honors readonly when recompiling", func() {
		writeConfig("default_profile: p\nprofiles:\n  p:\n    url: x\n    readonly: true\n" + baseRules)
		Expect(rl.Reload()).To(Succeed())
		for _, r := range engine.Rules() {
			Expect(r.DryRun).To(BeTrue())
		}
	})

	It("re-resolves the profile it was started with, not the new default", func() {
		writeConfig("default_profile: q\nprofiles:\n  q:\n    url: x\n    rules:\n      - {name: q-rule, resource: query, when: 'true', action: log}\n  p:\n    url: x\n" + baseRules)
		Expect(rl.Reload()).To(Succeed())
		Expect(ruleNames()).To(Equal([]string{"slow-query", "long-tx"}))
	})

	Describe("protect: block", func() {
		const protectedURL = "postgres://u:" + secretPassword + "@h/db"

		It("applies a changed protect: block on reload and names only the fields", func() {
			Expect(engine.Safety()).To(Equal(rules.DefaultSafety()))
			writeConfig("default_profile: p\nprofiles:\n  p:\n    url: \"" + protectedURL + "\"\n" +
				"    max_actions_per_tick: 2\n    max_actions_per_minute: 7\n" +
				"    protect:\n      users: [billing-owner]\n      apps: ['pg_dump*']\n      superusers: false\n" + baseRules)
			Expect(rl.Reload()).To(Succeed())

			s := engine.Safety()
			Expect(s.Users).To(Equal([]string{"billing-owner"}))
			Expect(s.Apps).To(Equal([]string{"pg_dump*"}))
			Expect(s.Superusers).To(BeFalse())
			Expect(s.MaxActionsPerTick).To(Equal(2))
			Expect(s.MaxActionsPerMinute).To(Equal(7))
			out := logs.String()
			Expect(out).To(ContainSubstring("safety settings changed and applied"))
			Expect(out).To(ContainSubstring("protect.superusers,protect.users,protect.apps,max_actions_per_tick,max_actions_per_minute"))
			Expect(out).NotTo(ContainSubstring("billing-owner"))
			Expect(out).NotTo(ContainSubstring("pg_dump"))
		})

		It("does not log a safety change when protect: is unchanged", func() {
			Expect(rl.Reload()).To(Succeed())
			Expect(logs.String()).NotTo(ContainSubstring("safety settings"))
		})

		It("keeps the old rules and the old safety when protect: is invalid", func() {
			writeConfig("default_profile: p\nprofiles:\n  p:\n    url: x\n    protect:\n      users: [\"\"]\n" +
				strings.Replace(baseRules, "1s", "9s", 1))
			err := rl.Reload()
			Expect(err).To(MatchError(ContainSubstring("protect")))
			Expect(engine.Safety()).To(Equal(rules.DefaultSafety()))
			Expect(engine.Rules()[0].Expression).To(Equal("duration > duration('1s')"))
			Expect(logs.String()).To(ContainSubstring("keeping previous rules"))
		})

		It("keeps everything when a cap is negative", func() {
			writeConfig("default_profile: p\nprofiles:\n  p:\n    url: x\n    max_actions_per_minute: -1\n" + baseRules)
			Expect(rl.Reload()).To(HaveOccurred())
			Expect(engine.Safety()).To(Equal(rules.DefaultSafety()))
		})

		// The config package validates protect: on load, so these specs inject
		// profiles that bypass it and reach the reloader's own check.
		injected := func(p config.Profile) func() (*config.Config, error) {
			p.URL = "x"
			p.Rules = []rules.RuleConfig{{Name: "slow-query", Resource: "query", When: "true", Action: "log"}}
			return func() (*config.Config, error) {
				return &config.Config{Profiles: map[string]config.Profile{"p": p}}, nil
			}
		}
		neg := -1

		DescribeTable("fails closed on a protect: block the loader did not validate",
			func(p config.Profile) {
				rl.load = injected(p)
				before := engine.Safety()
				err := rl.Reload()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(HavePrefix("resolving profile:"))
				Expect(err.Error()).NotTo(ContainSubstring("loading config"))
				Expect(engine.Safety()).To(Equal(before))
				Expect(ruleNames()).To(Equal([]string{"slow-query", "long-tx"}))
				Expect(engine.Rules()[0].Expression).To(Equal("duration > duration('1s')"))
			},
			Entry("empty protected user", config.Profile{Protect: &rules.ProtectConfig{Users: []string{""}}}),
			Entry("glob in protected user", config.Profile{Protect: &rules.ProtectConfig{Users: []string{"a*"}}}),
			Entry("negative per-minute cap", config.Profile{MaxActionsPerMinute: &neg}),
		)

		It("warns, and reports the wait, when a reload has to wait for the tick in progress", func() {
			built, err := rules.BuildRules([]rules.RuleConfig{{Name: "blk", Resource: "query", When: "true", Action: "terminate"}}, false)
			Expect(err).NotTo(HaveOccurred())
			blocker := &blockingAction{entered: make(chan struct{}), release: make(chan struct{})}
			built[0].Action = blocker
			eng := rules.NewEngine(built, nil, rules.WithSafety(rules.Safety{}))
			wrl := &reloader{load: config.Load, profile: "p", engine: eng}

			tickDone := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(tickDone)
				eng.Evaluate(context.Background(), rules.Snapshot{Queries: []client.Query{{
					ResourceBase: client.ResourceBase{PID: 1, State: "active", BackendType: "client backend"},
				}}})
			}()
			Eventually(blocker.entered).Should(BeClosed())

			reloaded := make(chan error, 1)
			go func() { reloaded <- wrl.Reload() }()
			Eventually(logs.String).Should(ContainSubstring("waiting for the current evaluation tick to finish"))
			Consistently(reloaded, 100*time.Millisecond).ShouldNot(Receive())
			Expect(logs.String()).NotTo(ContainSubstring("new rules and limits are live"))

			close(blocker.release)
			Eventually(tickDone).Should(BeClosed())
			Eventually(reloaded).Should(Receive(BeNil()))
			Expect(logs.String()).To(ContainSubstring("new rules and limits are live"))
			Expect(logs.String()).To(ContainSubstring("waited="))
		})

		It("does not mention waiting when no tick is running", func() {
			Expect(rl.Reload()).To(Succeed())
			Expect(logs.String()).NotTo(ContainSubstring("waiting for the current evaluation tick"))
		})
	})

	Describe("readonly", func() {
		It("warns that a changed readonly needs a restart, and says nothing when unchanged", func() {
			Expect(rl.Reload()).To(Succeed())
			Expect(logs.String()).NotTo(ContainSubstring("readonly changed"))

			writeConfig("default_profile: p\nprofiles:\n  p:\n    url: x\n    readonly: true\n" + baseRules)
			Expect(rl.Reload()).To(Succeed())
			out := logs.String()
			Expect(out).To(ContainSubstring("level=WARN"))
			Expect(out).To(ContainSubstring("readonly changed; restart tuskd to apply it"))
		})

		It("makes the profile readonly with --readonly, and leaves it as the file says without", func() {
			cfg, err := config.Load()
			Expect(err).NotTo(HaveOccurred())
			p, err := resolveDaemonProfile(cfg, "p", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Readonly).To(BeFalse())
			p, err = resolveDaemonProfile(cfg, "p", true)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Readonly).To(BeTrue())
			Expect(p.DBOptions()).To(HaveLen(1), "the database layer refuses signals too")
		})

		It("keeps --readonly through a reload of a profile that is not readonly", func() {
			rl.forceReadonly = true
			rl.readonly = true
			Expect(rl.Reload()).To(Succeed())
			for _, r := range engine.Rules() {
				Expect(r.DryRun).To(BeTrue())
			}
			Expect(logs.String()).NotTo(ContainSubstring("readonly changed"))
		})
	})

	It("diffSafety covers every field of rules.Safety", func() {
		t := reflect.TypeOf(rules.Safety{})
		for i := 0; i < t.NumField(); i++ {
			after := reflect.New(t).Elem()
			f := after.Field(i)
			switch f.Kind() {
			case reflect.Bool:
				f.SetBool(true)
			case reflect.Int:
				f.SetInt(3)
			case reflect.Slice:
				f.Set(reflect.ValueOf([]string{"x"}))
			default:
				Fail("unhandled Safety field kind for " + t.Field(i).Name + "; teach this spec and diffSafety about it")
			}
			Expect(diffSafety(rules.Safety{}, after.Interface().(rules.Safety))).NotTo(BeEmpty(),
				"diffSafety does not report a change to Safety.%s", t.Field(i).Name)
		}
	})

	Describe("audit reopen", func() {
		It("moves to a fresh file after the old one is renamed", func() {
			dir := GinkgoT().TempDir()
			path := filepath.Join(dir, "audit.jsonl")
			out, closeAudit, reopen, err := openAudit(path, nil)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = closeAudit() })
			rl = newReloader("p", reopen)
			engine.SetEventSink(audit.NewJSONSink(out))
			src := &fakeSource{queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 1, State: "active"}, Duration: 2 * time.Second}}}

			evaluate(context.Background(), engine, fetch(src))
			rotated := path + ".1"
			Expect(os.Rename(path, rotated)).To(Succeed())
			Expect(rl.Reload()).To(Succeed())

			// A new violation after rotation (different PID) must land in the new file.
			src.queries[0].PID = 2
			evaluate(context.Background(), engine, fetch(src))

			old, err := os.ReadFile(rotated) //nolint:gosec // test path
			Expect(err).NotTo(HaveOccurred())
			fresh, err := os.ReadFile(path) //nolint:gosec // test path
			Expect(err).NotTo(HaveOccurred())
			Expect(string(old)).To(ContainSubstring(`"pid":1`))
			Expect(string(old)).NotTo(ContainSubstring(`"pid":2`))
			var rec map[string]any
			Expect(json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(fresh)), "\n")[0]), &rec)).To(Succeed())
			Expect(rec).To(HaveKeyWithValue("pid", float64(2)))
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
		})

		It("has nothing to reopen for stdout", func() {
			_, _, reopen, err := openAudit("-", &bytes.Buffer{})
			Expect(err).NotTo(HaveOccurred())
			Expect(reopen).To(BeNil())
			Expect(newReloader("p", reopen).Reload()).To(Succeed())
		})

		It("still reopens the audit file when the config is bad, and reports both failures", func() {
			reopened := 0
			rl = newReloader("p", func() error { reopened++; return os.ErrPermission })
			writeConfig("profiles: [")
			err := rl.Reload()
			Expect(reopened).To(Equal(1))
			Expect(err).To(MatchError(ContainSubstring("reopening audit log")))
			Expect(err).To(MatchError(ContainSubstring("loading config")))
			Expect(ruleNames()).To(Equal([]string{"slow-query", "long-tx"}))
		})
	})

	It("is race-free with concurrent reloads and evaluation", func() {
		var n atomic.Int64
		a := ruleCfg("a", "true")
		b := ruleCfg("b", "false")
		rl.load = func() (*config.Config, error) {
			rc := a
			if n.Add(1)%2 == 0 {
				rc = b
			}
			return &config.Config{DefaultProfile: "p", Profiles: map[string]config.Profile{"p": {Rules: rc}}}, nil
		}
		src := &fakeSource{queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 7, State: "active"}}}}

		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				evaluate(ctx, engine, fetch(src))
				_ = engine.Rules()
			}
		}()
		var rwg sync.WaitGroup
		for i := 0; i < 4; i++ {
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				defer GinkgoRecover()
				for j := 0; j < 50; j++ {
					Expect(rl.Reload()).To(Succeed())
				}
			}()
		}
		rwg.Wait()
		cancel()
		wg.Wait()
		Expect(n.Load()).To(BeEquivalentTo(200))
	})
})

func ruleCfg(name, when string) []rules.RuleConfig {
	return []rules.RuleConfig{{Name: name, Resource: "query", When: when, Action: "log", DryRun: true}}
}

var _ = Describe("diffRules", func() {
	It("returns sorted added, removed and changed names", func() {
		before := []rules.Rule{mustRule("b", "query", "true", "log"), mustRule("a", "query", "true", "log"), mustRule("same", "query", "true", "log")}
		after := []rules.Rule{mustRule("d", "query", "true", "log"), mustRule("c", "query", "true", "log"), mustRule("a", "query", "false", "log"), mustRule("same", "query", "true", "log")}
		added, removed, changed := diffRules(before, after)
		Expect(added).To(Equal([]string{"c", "d"}))
		Expect(removed).To(Equal([]string{"b"}))
		Expect(changed).To(Equal([]string{"a"}))
	})
})

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
