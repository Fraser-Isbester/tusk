package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// fakeClock is a settable clock; tests never sleep.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func scrape(t *telemetry) string {
	var b strings.Builder
	_, err := t.reg.WriteTo(&b)
	Expect(err).NotTo(HaveOccurred())
	return b.String()
}

// sample matches one exposition line exactly, e.g. `tuskd_rules{state="enabled"} 2`.
func sample(series string, v string) OmegaMatcher {
	return ContainSubstring("\n" + series + " " + v + "\n")
}

func absent(series string) OmegaMatcher {
	return Not(ContainSubstring("\n" + series + " "))
}

// violation drives events through a real ViolationStore so the sink sees the
// same sequences the engine produces.
func newStore(t *telemetry, max int) *rules.ViolationStore {
	s := rules.NewViolationStore(time.Hour, max)
	s.SetEventSink(t)
	return s
}

// liveTxns is a LiveSet in which only the transaction targets of record (one
// per pid) are live.
func liveTxns(pids ...int) rules.LiveSet {
	m := map[client.TargetKey]bool{}
	for _, pid := range pids {
		m[client.BackendTarget(client.BackendID{PID: pid}).Key()] = true
	}
	return rules.LiveSet{Transactions: m}
}

func record(s *rules.ViolationStore, pid int, dry bool) uint64 {
	id, act := s.RecordOrUpdate(rules.Violation{
		RuleName: "kill", ResourceType: rules.ResourceTransaction, Target: client.BackendTarget(client.BackendID{PID: pid}),
		ActionName: "terminate", Active: true, DryRun: dry,
		Events: []rules.ViolationEvent{{Time: time.Now(), Kind: rules.EventDetected}},
	}, 0)
	Expect(act).To(BeTrue())
	return id
}

func ev(k rules.EventKind, manual bool) rules.ViolationEvent {
	return rules.ViolationEvent{Time: time.Now(), Kind: k, Manual: manual}
}

var _ = Describe("telemetry", func() {
	var (
		clock *fakeClock
		tel   *telemetry
	)
	BeforeEach(func() {
		clock = newFakeClock()
		tel = newTelemetry(clock.Now, 2*time.Second)
	})

	Describe("build info and initial series", func() {
		It("exports build info, zeroed fetch counters and reload counters", func() {
			out := scrape(tel)
			Expect(out).To(MatchRegexp(`\ntuskd_build_info\{version="[^"]+",commit="[^"]+"\} 1\n`))
			Expect(out).To(sample(`tuskd_fetch_errors_total{resource="locks"}`, "0"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="failure"}`, "0"))
		})
	})

	Describe("ViolationEvent", func() {
		It("counts an executed automatic action exactly once", func() {
			s := newStore(tel, 100)
			id := record(s, 10, false)
			s.AppendEvents(id, ev(rules.EventAction, false), ev(rules.EventCooldown, false), ev(rules.EventSent, false))

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_actions_total{rule="kill",action="terminate",result="executed"}`, "1"))
			Expect(out).To(absent(`tuskd_actions_total{rule="kill",action="terminate",result="dry_run"}`))
			Expect(out).To(absent(`tuskd_actions_total{rule="kill",action="terminate",result="failed"}`))
			Expect(out).To(sample(`tuskd_violations_detected_total{rule="kill",resource="transaction"}`, "1"))
			Expect(out).To(sample(`tuskd_violations_active{rule="kill"}`, "1"))
		})

		It("counts a failed action as failed and not executed", func() {
			s := newStore(tel, 100)
			id := record(s, 10, false)
			s.AppendEvents(id, ev(rules.EventAction, false), ev(rules.EventError, false))

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_actions_total{rule="kill",action="terminate",result="failed"}`, "1"))
			Expect(out).To(absent(`tuskd_actions_total{rule="kill",action="terminate",result="executed"}`))
		})

		It("counts a dry-run action once, on its action event", func() {
			s := newStore(tel, 100)
			id := record(s, 10, true)
			s.AppendEvents(id, ev(rules.EventAction, false), ev(rules.EventCooldown, false))

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_actions_total{rule="kill",action="terminate",result="dry_run"}`, "1"))
			Expect(out).To(absent(`tuskd_actions_total{rule="kill",action="terminate",result="executed"}`))
		})

		It("counts a manual action on a dry-run rule as executed, not dry_run", func() {
			s := newStore(tel, 100)
			id := record(s, 10, true)
			s.AppendEvents(id, ev(rules.EventAction, true), ev(rules.EventSent, true))

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_actions_total{rule="kill",action="terminate",result="executed"}`, "1"))
			Expect(out).To(absent(`tuskd_actions_total{rule="kill",action="terminate",result="dry_run"}`))
		})

		It("decrements active violations when they close", func() {
			s := newStore(tel, 100)
			record(s, 10, true)
			record(s, 11, true)
			Expect(scrape(tel)).To(sample(`tuskd_violations_active{rule="kill"}`, "2"))

			s.MarkActive(liveTxns(11)) // pid 10 vanished
			Expect(scrape(tel)).To(sample(`tuskd_violations_active{rule="kill"}`, "1"))
			s.MarkActive(liveTxns())
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_violations_active{rule="kill"}`, "0"))
			Expect(out).To(sample(`tuskd_violations_detected_total{rule="kill",resource="transaction"}`, "2"))
		})

		It("decrements active violations on an evicted closed event", func() {
			s := newStore(tel, 1)
			record(s, 10, true)
			record(s, 11, true) // over the cap: pid 10 is evicted with a closed event
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_violations_detected_total{rule="kill",resource="transaction"}`, "2"))
			Expect(out).To(sample(`tuskd_violations_active{rule="kill"}`, "1"))
		})

		It("is driven end to end by the engine for a dry-run rule", func() {
			engine := rules.NewEngine(nil, nil, rules.WithRetention(time.Minute, 100))
			engine.UpdateRules([]rules.Rule{mustRule("idle", "transaction", "xact_duration > duration('1s')", "terminate")})
			engine.SetEventSink(multiSink{tel})
			tel.SetRules(engine.Rules())

			src := &fakeSource{txns: []client.Transaction{
				{ResourceBase: client.ResourceBase{PID: 7, State: "idle in transaction"}, XactDuration: 5 * time.Second},
			}}
			evaluate(context.Background(), engine, fetch(src))

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_actions_total{rule="idle",action="terminate",result="dry_run"}`, "1"))
			Expect(out).To(sample(`tuskd_violations_active{rule="idle"}`, "1"))

			src.txns = nil
			evaluate(context.Background(), engine, fetch(src))
			Expect(scrape(tel)).To(sample(`tuskd_violations_active{rule="idle"}`, "0"))
		})
	})

	Describe("ObserveTick", func() {
		It("records evaluation counters, timestamps, rows and per-resource fetch errors", func() {
			tel.ObserveTick(tickResult{Duration: 30 * time.Millisecond, Queries: 4, Transactions: 2, Locks: 1})
			out := scrape(tel)
			Expect(out).To(sample("tuskd_evaluations_total", "1"))
			Expect(out).To(sample("tuskd_last_evaluation_timestamp_seconds", "1.7e+09"))
			Expect(out).To(sample("tuskd_last_successful_evaluation_timestamp_seconds", "1.7e+09"))
			Expect(out).To(sample("tuskd_evaluation_duration_seconds_count", "1"))
			Expect(out).To(sample(`tuskd_evaluation_duration_seconds_bucket{le="0.025"}`, "0"))
			Expect(out).To(sample(`tuskd_evaluation_duration_seconds_bucket{le="0.05"}`, "1"))
			Expect(out).To(sample(`tuskd_snapshot_resources{resource="queries"}`, "4"))

			clock.Advance(time.Minute)
			tel.ObserveTick(tickResult{LocksErr: errors.New("boom"), Queries: 9})
			out = scrape(tel)
			Expect(out).To(sample("tuskd_evaluations_total", "2"))
			Expect(out).To(sample(`tuskd_fetch_errors_total{resource="locks"}`, "1"))
			Expect(out).To(sample(`tuskd_fetch_errors_total{resource="queries"}`, "0"))
			// The failed tick advances the evaluation timestamp but not the successful one.
			Expect(out).To(sample("tuskd_last_evaluation_timestamp_seconds", "1.70000006e+09"))
			Expect(out).To(sample("tuskd_last_successful_evaluation_timestamp_seconds", "1.7e+09"))
			// A failed fetch keeps the previous row count.
			Expect(out).To(sample(`tuskd_snapshot_resources{resource="locks"}`, "1"))
			Expect(out).To(sample(`tuskd_snapshot_resources{resource="queries"}`, "9"))
		})
	})

	Describe("evaluate", func() {
		It("reports per-resource errors and row counts", func() {
			engine := rules.NewEngine(nil, nil, rules.WithRetention(time.Minute, 10))
			src := &fakeSource{
				queries: []client.Query{{}, {}},
				txnErr:  errors.New("x"),
			}
			res := evaluate(context.Background(), engine, fetch(src))
			Expect(res.failed()).To(Equal([]string{"transactions"}))
			Expect(res.Queries).To(Equal(2))
			Expect(res.Duration).To(BeNumerically(">=", 0))
		})
	})

	Describe("readiness", func() {
		It("is not ready before the first tick", func() {
			Expect(tel.health.Ready()).To(MatchError(ContainSubstring("no evaluation")))
		})

		It("flips to 503-worthy on a failed fetch and recovers on the next good tick", func() {
			tel.ObserveTick(tickResult{})
			Expect(tel.health.Ready()).To(Succeed())

			clock.Advance(2 * time.Second)
			tel.ObserveTick(tickResult{QueriesErr: errors.New("down"), LocksErr: errors.New("down")})
			err := tel.health.Ready()
			Expect(err).To(MatchError(ContainSubstring("queries, locks")))
			Expect(err.Error()).NotTo(ContainSubstring("\n"))

			clock.Advance(2 * time.Second)
			tel.ObserveTick(tickResult{})
			Expect(tel.health.Ready()).To(Succeed())
		})

		It("goes stale after max(3*interval, 10s) without a completed tick", func() {
			tel.ObserveTick(tickResult{})
			clock.Advance(10 * time.Second)
			Expect(tel.health.Ready()).To(Succeed()) // 3*2s < 10s floor
			clock.Advance(time.Second)
			Expect(tel.health.Ready()).To(MatchError(ContainSubstring("limit 10s")))
		})

		It("scales the stale limit with long intervals", func() {
			h := &health{clock: clock.Now, interval: time.Minute}
			h.ObserveTick(tickResult{})
			clock.Advance(179 * time.Second)
			Expect(h.Ready()).To(Succeed())
			clock.Advance(2 * time.Second)
			Expect(h.Ready()).To(HaveOccurred())
		})
	})

	Describe("rules and reloads", func() {
		var (
			engine  *rules.Engine
			cfgPath string
			rl      *reloader
		)
		write := func(s string) { Expect(os.WriteFile(cfgPath, []byte(s), 0o600)).To(Succeed()) }

		BeforeEach(func() {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			Expect(os.MkdirAll(filepath.Join(home, ".config", "tusk"), 0o700)).To(Succeed())
			cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
			write(profileYAML("postgres://u@h/db", baseRules))

			cfg, err := config.Load()
			Expect(err).NotTo(HaveOccurred())
			p, err := cfg.ResolveProfile("p")
			Expect(err).NotTo(HaveOccurred())
			built, err := rules.BuildRules(p.Rules, false)
			Expect(err).NotTo(HaveOccurred())
			engine = rules.NewEngine(built, nil, rules.WithRetention(time.Minute, 100))
			engine.SetEventSink(tel)
			tel.SetRules(engine.Rules())
			tel.MarkConfigLoaded()
			rl = &reloader{load: config.Load, profile: "p", engine: engine, conn: connectionOf(p), obs: tel}
		})

		It("exports the initial rule counts and config timestamp", func() {
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_rules{state="enabled"}`, "2"))
			Expect(out).To(sample(`tuskd_rules{state="disabled"}`, "0"))
			Expect(out).To(sample("tuskd_config_last_reload_success_timestamp_seconds", "1.7e+09"))
		})

		It("updates the rules gauge and success counters after a reload, and keeps removed rules' series", func() {
			clock.Advance(time.Hour)
			write(profileYAML("postgres://u@h/db", `    rules:
      - name: slow-query
        resource: query
        when: "duration > duration('5s')"
        action: cancel
        dry_run: true
      - name: off
        resource: lock
        when: "true"
        action: log
        enabled: false
`))
			Expect(rl.Reload()).To(Succeed())

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_rules{state="enabled"}`, "1"))
			Expect(out).To(sample(`tuskd_rules{state="disabled"}`, "1"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="success"}`, "1"))
			Expect(out).To(sample("tuskd_config_last_reload_success_timestamp_seconds", "1.7000036e+09"))
			Expect(out).To(sample(`tuskd_violations_active{rule="long-tx"}`, "0"))
		})

		It("counts a reload that only changes protect: as a success", func() {
			clock.Advance(time.Hour)
			write("default_profile: p\nprofiles:\n  p:\n    url: \"postgres://u@h/db\"\n    protect:\n      users: [ops]\n" + baseRules)
			Expect(rl.Reload()).To(Succeed())

			Expect(engine.Safety().Users).To(Equal([]string{"ops"}))
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_config_reloads_total{result="success"}`, "1"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="failure"}`, "0"))
			Expect(out).To(sample("tuskd_config_last_reload_success_timestamp_seconds", "1.7000036e+09"))
		})

		It("counts an invalid protect: as a failed reload, like an invalid rule", func() {
			write("default_profile: p\nprofiles:\n  p:\n    url: x\n    protect:\n      apps: [\"\"]\n" + baseRules)
			Expect(rl.Reload()).To(HaveOccurred())

			Expect(engine.Safety()).To(Equal(rules.DefaultSafety()))
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_config_reloads_total{result="failure"}`, "1"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="success"}`, "0"))
		})

		It("counts a protect: the loader did not validate as a failed reload and keeps the old safety", func() {
			rl.load = func() (*config.Config, error) {
				return &config.Config{Profiles: map[string]config.Profile{"p": {
					URL:     "x",
					Protect: &rules.ProtectConfig{Users: []string{""}},
					Rules:   []rules.RuleConfig{{Name: "only", Resource: "query", When: "true", Action: "log"}},
				}}}, nil
			}
			before := engine.Safety()
			err := rl.Reload()
			Expect(err).To(MatchError(ContainSubstring("protect.users")))

			Expect(engine.Safety()).To(Equal(before))
			Expect(engine.Rules()).To(HaveLen(2))
			out := scrape(tel)
			Expect(out).To(sample(`tuskd_config_reloads_total{result="failure"}`, "1"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="success"}`, "0"))
		})

		It("counts a failed reload and leaves the gauges and timestamp alone", func() {
			clock.Advance(time.Hour)
			write("not: [valid")
			Expect(rl.Reload()).To(HaveOccurred())

			out := scrape(tel)
			Expect(out).To(sample(`tuskd_config_reloads_total{result="failure"}`, "1"))
			Expect(out).To(sample(`tuskd_config_reloads_total{result="success"}`, "0"))
			Expect(out).To(sample(`tuskd_rules{state="enabled"}`, "2"))
			Expect(out).To(sample("tuskd_config_last_reload_success_timestamp_seconds", "1.7e+09"))
		})
	})

	Describe("audit write error counting", func() {
		It("counts failed and short writes and passes errors through", func() {
			w := tel.countAuditErrors(failingWriter{})
			_, err := w.Write([]byte("x"))
			Expect(err).To(HaveOccurred())
			_, err = tel.countAuditErrors(shortWriter{}).Write([]byte("xyz"))
			Expect(err).To(MatchError(io.ErrShortWrite))
			Expect(scrape(tel)).To(sample("tuskd_audit_write_errors_total", "2"))
		})

		It("preserves Sync only when the underlying writer has it, and counts sync failures", func() {
			_, plain := tel.countAuditErrors(struct{ io.Writer }{io.Discard}).(interface{ Sync() error })
			Expect(plain).To(BeFalse())

			w := tel.countAuditErrors(syncFail{io.Discard})
			s, ok := w.(interface{ Sync() error })
			Expect(ok).To(BeTrue())
			Expect(s.Sync()).To(HaveOccurred())
			Expect(scrape(tel)).To(sample("tuskd_audit_write_errors_total", "1"))
		})
	})
})

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

type syncFail struct{ io.Writer }

func (syncFail) Sync() error { return errors.New("fsync") }
