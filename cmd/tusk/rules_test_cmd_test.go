package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// fakeSource implements only the three read methods: it has no way to signal a
// backend, which the compiler proves by assigning it to rules.Source.
type fakeSource struct {
	snaps    []rules.Snapshot // snapshot served on sample i (last one repeats)
	tick     int
	failWith error
}

var _ rules.Source = (*fakeSource)(nil)

func (f *fakeSource) cur() rules.Snapshot {
	if len(f.snaps) == 0 {
		return rules.Snapshot{}
	}
	return f.snaps[min(f.tick, len(f.snaps)-1)]
}

func (f *fakeSource) GetActiveQueries(context.Context) ([]client.Query, error) {
	if f.failWith != nil {
		return nil, f.failWith
	}
	return f.cur().Queries, nil
}
func (f *fakeSource) GetTransactions(context.Context) ([]client.Transaction, error) {
	return f.cur().Transactions, nil
}
func (f *fakeSource) GetLocks(context.Context) ([]client.Lock, error) {
	l := f.cur().Locks
	f.tick++ // last read of a sample
	return l, nil
}

func idleTxn(pid int) client.Transaction {
	return client.Transaction{
		ResourceBase: client.ResourceBase{PID: pid, User: "app", App: "web", Database: "shop", State: "idle in transaction",
			BackendStart: time.Unix(1_700_000_000+int64(pid), 0)},
		XactStart:    time.Unix(1_700_001_000+int64(pid), 0),
		XactDuration: 3 * time.Minute,
		QueryText:    "SELECT *\n  FROM orders",
	}
}

var _ = Describe("tusk rules test", func() {
	var (
		cfgPath string
		src     *fakeSource
		opened  int
		gotDSN  string
		openErr error
		waits   []time.Duration
		// cancelAtWait makes the nth wait (1-based) report cancellation; 0 = never.
		cancelAtWait int
	)

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		for _, k := range []string{"DATABASE_URL", "PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGDATABASE"} {
			GinkgoT().Setenv(k, "")
		}
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
		src = &fakeSource{}
		opened, gotDSN, openErr, waits, cancelAtWait = 0, "", nil, nil, 0
	})

	writeConfig := func(s string) {
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(cfgPath, []byte(s), 0o600)).To(Succeed())
	}

	run := func(args ...string) (string, string, int) {
		deps := rulesTestDeps{
			open: func(_ context.Context, _ config.Profile, dsn string) (rules.Source, func(), error) {
				opened++
				gotDSN = dsn
				if openErr != nil {
					return nil, nil, openErr
				}
				return src, func() {}, nil
			},
			wait: func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				if cancelAtWait > 0 && len(waits) == cancelAtWait {
					return context.Canceled
				}
				return nil // no real sleep
			},
			now: func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
		}
		cmd := newRulesCmdWith(deps)
		var out, errb bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errb)
		cmd.SetArgs(append([]string{"test"}, args...))
		err := cmd.Execute()
		code := 0
		if err != nil {
			code = exitCodeFor(err)
		}
		return out.String(), errb.String(), code
	}

	const cfg = `
default_profile: dev
profiles:
  dev:
    url: postgres://localhost/dev
    refresh_interval: 2s
    rules:
      - name: idle-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('1m')"
        action: terminate
        cooldown: 5m
        dry_run: true
      - name: slow-query
        resource: query
        when: "duration > duration('30s')"
        action: cancel
      - name: off-rule
        enabled: false
        resource: transaction
        when: "lock_count > 100"
        action: log
`

	asJSON := func(out string) map[string]any {
		GinkgoHelper()
		var m map[string]any
		Expect(json.Unmarshal([]byte(out), &m)).To(Succeed(), out)
		return m
	}
	ruleNamed := func(m map[string]any, name string) map[string]any {
		GinkgoHelper()
		for _, r := range m["rules"].([]any) {
			if rm := r.(map[string]any); rm["name"] == name {
				return rm
			}
		}
		Fail("no rule " + name)
		return nil
	}

	Context("one snapshot", func() {
		BeforeEach(func() {
			writeConfig(cfg)
			src.snaps = []rules.Snapshot{{Transactions: []client.Transaction{idleTxn(41), idleTxn(42)}}}
		})

		It("exits 0 when rules match, and prints matches, action, cooldown and dry_run", func() {
			out, _, code := run("-P", "dev")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring("rule idle-txn [transaction]"))
			Expect(out).To(ContainSubstring("action: terminate, dry_run: true (recorded, never sent), cooldown 5m"))
			Expect(out).To(ContainSubstring("2 of 2 transactions would match"))
			Expect(out).To(MatchRegexp(`41\s+app\s+web\s+shop\s+idle in transaction\s+3m0s\s+SELECT \* FROM orders`))
			Expect(out).To(ContainSubstring("action: cancel, LIVE (would signal each matched backend), no cooldown"))
			Expect(out).To(ContainSubstring("disabled: the engine skips this rule"))
			Expect(out).To(ContainSubstring("ok: 3 rules, 1 with matches (2 matches)"))
		})

		It("uses the default profile when -P is omitted", func() {
			_, _, code := run()
			Expect(code).To(Equal(0))
			Expect(opened).To(Equal(1))
		})

		It("emits a stable JSON shape", func() {
			out, _, code := run("-P", "dev", "--format", "json")
			Expect(code).To(Equal(0))
			m := asJSON(out)
			Expect(m).To(HaveKeyWithValue("ok", true))
			Expect(m).To(HaveKeyWithValue("profile", "dev"))
			Expect(m).To(HaveKeyWithValue("ticks", BeNumerically("==", 1)))
			Expect(m).To(HaveKeyWithValue("interval_ms", BeNumerically("==", 2000)))
			Expect(m).To(HaveKeyWithValue("watch_ms", BeNumerically("==", 0)))
			Expect(m).To(HaveKeyWithValue("interrupted", false))
			Expect(m).To(HaveKeyWithValue("sampled_at", "2026-01-02T03:04:05Z"))
			Expect(m["summary"]).To(Equal(map[string]any{
				"rules": 3.0, "invalid": 0.0, "with_errors": 0.0, "with_matches": 1.0, "matches": 2.0}))

			r := ruleNamed(m, "idle-txn")
			for _, k := range []string{"name", "resource", "action", "enabled", "dry_run", "cooldown", "status",
				"findings", "evaluated", "match_count", "matches", "error_count", "errors"} {
				Expect(r).To(HaveKey(k))
			}
			Expect(r["status"]).To(Equal("ok"))
			Expect(r["dry_run"]).To(Equal(true))
			Expect(r["cooldown"]).To(Equal("5m"))
			Expect(r["match_count"]).To(BeNumerically("==", 2))
			Expect(r["errors"]).To(BeEmpty())
			first := r["matches"].([]any)[0].(map[string]any)
			Expect(first).To(Equal(map[string]any{
				"resource": "transaction", "pid": 41.0, "user": "app", "app": "web", "database": "shop",
				"state": "idle in transaction", "duration_ms": 180000.0, "query": "SELECT * FROM orders",
				"ticks_matched": 1.0}))

			// Empty collections are [] never null.
			off := ruleNamed(m, "off-rule")
			Expect(off["matches"]).To(Equal([]any{}))
			Expect(off["findings"]).NotTo(BeNil())
			Expect(off["enabled"]).To(Equal(false))
		})

		It("tests only the named rules with --rule (repeatable)", func() {
			out, _, code := run("-P", "dev", "--rule", "idle-txn", "--format", "json")
			Expect(code).To(Equal(0))
			Expect(asJSON(out)["rules"]).To(HaveLen(1))

			out, _, _ = run("-P", "dev", "--rule", "idle-txn", "--rule", "off-rule", "--format", "json")
			Expect(asJSON(out)["rules"]).To(HaveLen(2))
		})

		It("exits 2 for an unknown rule, listing the available ones, without connecting", func() {
			_, errOut, code := run("-P", "dev", "--rule", "nope")
			Expect(code).To(Equal(2))
			Expect(errOut).To(ContainSubstring(`unknown rule "nope"`))
			Expect(errOut).To(ContainSubstring("idle-txn"))
			Expect(opened).To(BeZero())
		})

		It("passes a connection string argument through, keeping the profile's rules", func() {
			_, _, code := run("-P", "dev", "postgres://other/db")
			Expect(code).To(Equal(0))
			Expect(gotDSN).To(Equal("postgres://other/db"))
		})

		It("forces dry_run for a readonly profile", func() {
			writeConfig(strings.Replace(cfg, "refresh_interval: 2s", "readonly: true", 1))
			out, _, code := run("-P", "dev", "--format", "json")
			Expect(code).To(Equal(0))
			Expect(ruleNamed(asJSON(out), "slow-query")["dry_run"]).To(Equal(true))
		})
	})

	Context("failures", func() {
		It("exits 1 and skips evaluation of a rule that fails validation", func() {
			writeConfig(cfg + `
      - name: broken
        resource: query
        when: "nope > 1"
        action: log
`)
			out, _, code := run("-P", "dev", "--format", "json")
			Expect(code).To(Equal(1))
			m := asJSON(out)
			Expect(m["ok"]).To(Equal(false))
			b := ruleNamed(m, "broken")
			Expect(b["status"]).To(Equal("invalid"))
			Expect(b["findings"]).NotTo(BeEmpty())
			// The valid rules were still evaluated.
			Expect(ruleNamed(m, "idle-txn")["status"]).To(Equal("ok"))
			Expect(opened).To(Equal(1))
		})

		It("does not connect at all when every selected rule is invalid", func() {
			writeConfig(`
profiles:
  dev:
    url: postgres://localhost/dev
    rules:
      - name: broken
        resource: query
        when: "nope > 1"
        action: log
`)
			out, _, code := run("-P", "dev")
			Expect(code).To(Equal(1))
			Expect(out).To(ContainSubstring("INVALID"))
			Expect(opened).To(BeZero())
		})

		It("exits 1 and reports CEL runtime errors instead of calling them no-match", func() {
			writeConfig(`
profiles:
  dev:
    url: postgres://localhost/dev
    rules:
      - name: boom
        resource: query
        when: "int(app) > 0"
        action: log
`)
			src.snaps = []rules.Snapshot{{Queries: []client.Query{
				{ResourceBase: client.ResourceBase{PID: 7, App: "web"}},
				{ResourceBase: client.ResourceBase{PID: 8, App: "12"}},
			}}}
			out, _, code := run("-P", "dev")
			Expect(code).To(Equal(1))
			Expect(out).To(ContainSubstring("ERROR: 1 CEL evaluation error"))
			Expect(out).To(ContainSubstring("pid 7:"))
			Expect(out).To(ContainSubstring("FAILED"))

			out, _, _ = run("-P", "dev", "--format", "json")
			r := ruleNamed(asJSON(out), "boom")
			Expect(r["status"]).To(Equal("error"))
			Expect(r["error_count"]).To(BeNumerically("==", 1))
			Expect(r["match_count"]).To(BeNumerically("==", 1)) // pid 8 still matches
		})

		It("exits 2 when the database cannot be reached", func() {
			writeConfig(cfg)
			openErr = errors.New("connection refused")
			_, errOut, code := run("-P", "dev")
			Expect(code).To(Equal(2))
			Expect(errOut).To(ContainSubstring("connecting"))
		})

		It("exits 2 when reading database state fails", func() {
			writeConfig(cfg)
			src.failWith = errors.New("boom")
			_, _, code := run("-P", "dev")
			Expect(code).To(Equal(2))
		})

		It("exits 2 for an unknown profile, a profile without rules, and bad flags", func() {
			writeConfig(`
profiles:
  dev:
    url: postgres://localhost/dev
`)
			_, _, code := run("-P", "nope")
			Expect(code).To(Equal(2))
			_, errOut, code := run("-P", "dev")
			Expect(code).To(Equal(2))
			Expect(errOut).To(ContainSubstring("no rules"))
			_, _, code = run("-P", "dev", "--format", "xml")
			Expect(code).To(Equal(2))
			_, _, code = run("-P", "dev", "--watch", "-5s")
			Expect(code).To(Equal(2))
			_, _, code = run("-P", "dev", "--bogus")
			Expect(code).To(Equal(2))
			_, _, code = run("a", "b")
			Expect(code).To(Equal(2))
			Expect(opened).To(BeZero())
		})
	})

	Context("--watch", func() {
		BeforeEach(func() {
			writeConfig(cfg)
			// 4 samples (6s at 2s): 41 present in samples 0,1,3; 42 only in 2,3.
			src.snaps = []rules.Snapshot{
				{Transactions: []client.Transaction{idleTxn(41)}},
				{Transactions: []client.Transaction{idleTxn(41)}},
				{Transactions: []client.Transaction{idleTxn(42)}},
				{Transactions: []client.Transaction{idleTxn(41), idleTxn(42)}},
			}
		})

		It("samples at the profile interval, de-duplicates by identity and counts ticks", func() {
			out, _, code := run("-P", "dev", "--rule", "idle-txn", "--watch", "6s", "--format", "json")
			Expect(code).To(Equal(0))
			Expect(waits).To(Equal([]time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}))
			m := asJSON(out)
			Expect(m["ticks"]).To(BeNumerically("==", 4))
			Expect(m["watch_ms"]).To(BeNumerically("==", 6000))
			r := ruleNamed(m, "idle-txn")
			Expect(r["match_count"]).To(BeNumerically("==", 2))
			ms := r["matches"].([]any)
			Expect(ms[0].(map[string]any)["pid"]).To(BeNumerically("==", 41))
			Expect(ms[0].(map[string]any)["ticks_matched"]).To(BeNumerically("==", 3))
			Expect(ms[1].(map[string]any)["pid"]).To(BeNumerically("==", 42))
			Expect(ms[1].(map[string]any)["ticks_matched"]).To(BeNumerically("==", 2))
		})

		It("shows SEEN counts in human output", func() {
			out, _, code := run("-P", "dev", "--rule", "idle-txn", "--watch", "6s")
			Expect(code).To(Equal(0))
			Expect(out).To(ContainSubstring("4 samples over 6s at 2s"))
			Expect(out).To(MatchRegexp(`41\s.*\s3/4\s`))
			Expect(out).To(MatchRegexp(`42\s.*\s2/4\s`))
		})

		It("takes a single sample when --watch is shorter than the interval", func() {
			out, _, _ := run("-P", "dev", "--rule", "idle-txn", "--watch", "500ms", "--format", "json")
			Expect(asJSON(out)["ticks"]).To(BeNumerically("==", 1))
			Expect(waits).To(BeEmpty())
		})

		It("reports a partial result as interrupted, still exiting 0", func() {
			cancelAtWait = 2 // samples 0 and 1 taken, then interrupted
			out, _, code := run("-P", "dev", "--rule", "idle-txn", "--watch", "6s", "--format", "json")
			Expect(code).To(Equal(0))
			m := asJSON(out)
			Expect(m["interrupted"]).To(Equal(true))
			Expect(m["ticks"]).To(BeNumerically("==", 2))
		})
	})

	It("works on the starter pack installed by `rules init` and flags nothing on an empty database", func() {
		writeConfig("profiles:\n  dev:\n    url: postgres://localhost/dev\n")
		cmd := newRulesCmdWith(rulesTestDeps{})
		cmd.SetArgs([]string{"init", "-P", "dev"})
		cmd.SetOut(&bytes.Buffer{})
		Expect(cmd.Execute()).To(Succeed())

		out, _, code := run("-P", "dev", "--format", "json")
		Expect(code).To(Equal(0), out)
		m := asJSON(out)
		Expect(len(m["rules"].([]any))).To(BeNumerically(">=", 4))
		for _, r := range m["rules"].([]any) {
			Expect(r.(map[string]any)["status"]).To(Equal("ok"))
		}
	})
})

// The test command must be incapable of signaling a backend. Types enforce it
// (rulesTestDeps.open yields a rules.Source); this pins the source file too.
var _ = Describe("tusk rules test safety", func() {
	It("rules_test_cmd.go references no executor, engine, client package or signaling call", func() {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "rules_test_cmd.go", nil, 0)
		Expect(err).NotTo(HaveOccurred())

		for _, imp := range f.Imports {
			Expect(imp.Path.Value).NotTo(Equal(`"github.com/fraser-isbester/tusk/internal/client"`))
			Expect(imp.Path.Value).NotTo(ContainSubstring("pgx"))
		}
		forbidden := []string{"Execute", "Executor", "NewEngine", "Engine", "TerminateBackend", "CancelQuery",
			"ManualAction", "Pool", "TerminateAction", "CancelAction", "LogAction"}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				Expect(forbidden).NotTo(ContainElement(id.Name), "rules_test_cmd.go references %s", id.Name)
			}
			return true
		})
	})
})
