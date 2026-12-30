package rules_test

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func mkQuery(pid int, user, app, state string, d time.Duration, text string) client.Query {
	return client.Query{
		ResourceBase: client.ResourceBase{PID: pid, User: user, App: app, Database: "d", State: state,
			BackendStart: time.Unix(1_700_000_000+int64(pid), 0)},
		Duration:  d,
		QueryText: text,
	}
}

func mkTxn(pid int, app, state string, d time.Duration, locks int) client.Transaction {
	return client.Transaction{
		ResourceBase: client.ResourceBase{PID: pid, User: "u", App: app, Database: "d", State: state,
			BackendStart: time.Unix(1_700_000_000+int64(pid), 0)},
		XactStart:    time.Unix(1_700_001_000+int64(pid), 0),
		XactDuration: d,
		LockCount:    locks,
		QueryText:    "UPDATE t SET x = 1",
	}
}

func mkLock(blocked, blocking int, wait time.Duration) client.Lock {
	return client.Lock{
		BlockedPID: blocked, BlockingPID: blocking, BlockedUser: "bu", BlockingUser: "gu",
		BlockedApp: "web", BlockingApp: "batch", LockType: "relation", Mode: "AccessExclusiveLock",
		WaitDuration: wait, BlockedQuery: "ALTER TABLE t ADD COLUMN c int",
	}
}

func pids(ms []rules.Match) []int {
	out := make([]int, len(ms))
	for i, m := range ms {
		out[i] = m.PID
	}
	slices.Sort(out)
	return out
}

var _ = Describe("Preview", func() {
	snap := rules.Snapshot{
		Queries: []client.Query{
			mkQuery(1, "alice", "web", "active", 10*time.Second, "SELECT 1"),
			mkQuery(2, "bob", "web", "active", time.Second, "SELECT 2"),
			mkQuery(3, "alice", "batch", "idle", 0, ""),
		},
		Transactions: []client.Transaction{
			mkTxn(10, "web", "idle in transaction", 2*time.Minute, 3),
			mkTxn(11, "web", "active", 5*time.Second, 0),
		},
		Locks: []client.Lock{mkLock(20, 21, 30*time.Second), mkLock(22, 21, time.Second)},
	}

	DescribeTable("returns the matched resources for each resource type",
		func(cfg rules.RuleConfig, wantPIDs []int, wantEvaluated int) {
			r := compile(cfg, false)
			res := rules.Preview(r, snap)
			Expect(res.Rule).To(Equal(cfg.Name))
			Expect(res.Evaluated).To(Equal(wantEvaluated))
			Expect(pids(res.Matches)).To(Equal(wantPIDs))
			Expect(res.Errors).To(BeEmpty())
			Expect(res.ErrorCount).To(BeZero())
		},
		Entry("query", rules.RuleConfig{Name: "q", Resource: "query", Action: "log",
			When: "duration > duration('5s')"}, []int{1}, 3),
		Entry("transaction", rules.RuleConfig{Name: "t", Resource: "transaction", Action: "log",
			When: "state == 'idle in transaction' && lock_count > 0"}, []int{10}, 2),
		Entry("lock", rules.RuleConfig{Name: "l", Resource: "lock", Action: "log",
			When: "wait_duration > duration('10s')"}, []int{20}, 2),
		Entry("nothing matches", rules.RuleConfig{Name: "none", Resource: "query", Action: "log",
			When: "app == 'nope'"}, []int{}, 3),
	)

	It("fills in the identifying fields", func() {
		res := rules.Preview(compile(rules.RuleConfig{Name: "q", Resource: "query", Action: "log",
			When: "pid == 1"}, false), snap)
		Expect(res.Matches).To(HaveLen(1))
		Expect(res.Matches[0]).To(MatchFields(IgnoreExtras, Fields{
			"Resource":   Equal(rules.ResourceQuery),
			"PID":        Equal(1),
			"User":       Equal("alice"),
			"App":        Equal("web"),
			"Database":   Equal("d"),
			"State":      Equal("active"),
			"Duration":   Equal(10 * time.Second),
			"DurationMS": Equal(int64(10_000)),
			"Query":      Equal("SELECT 1"),
		}))

		lres := rules.Preview(compile(rules.RuleConfig{Name: "l", Resource: "lock", Action: "log",
			When: "blocked_pid == 20"}, false), snap)
		Expect(lres.Matches[0].BlockingPID).To(Equal(21))
		Expect(lres.Matches[0].BlockingUser).To(Equal("gu"))
		Expect(lres.Matches[0].User).To(Equal("bu"))
	})

	It("gives each resource a distinct, stable identity", func() {
		a := rules.Preview(compile(rules.RuleConfig{Name: "q", Resource: "query", Action: "log", When: "true"}, false), snap)
		b := rules.Preview(compile(rules.RuleConfig{Name: "q", Resource: "query", Action: "log", When: "true"}, false), snap)
		ids := map[string]bool{}
		for i, m := range a.Matches {
			Expect(m.Identity).To(Equal(b.Matches[i].Identity))
			ids[m.Identity] = true
		}
		Expect(ids).To(HaveLen(3))
	})

	It("truncates and flattens long multi-line queries", func() {
		long := "SELECT\n\t" + strings.Repeat("x", 500)
		res := rules.Preview(compile(rules.RuleConfig{Name: "q", Resource: "query", Action: "log", When: "true"}, false),
			rules.Snapshot{Queries: []client.Query{mkQuery(1, "u", "a", "active", 0, long)}})
		Expect(res.Matches[0].Query).To(HavePrefix("SELECT xxx"))
		Expect(res.Matches[0].Query).NotTo(ContainSubstring("\n"))
		Expect([]rune(res.Matches[0].Query)).To(HaveLen(rules.MaxMatchQueryLen))
		Expect(res.Matches[0].Query).To(HaveSuffix("..."))
	})

	It("evaluates a disabled rule (preview happens before enabling)", func() {
		off := false
		res := rules.Preview(compile(rules.RuleConfig{Name: "q", Enabled: &off, Resource: "query", Action: "log",
			When: "pid == 1"}, false), snap)
		Expect(res.Matches).To(HaveLen(1))
	})

	Describe("CEL runtime errors", func() {
		// int("web") type-checks (int(string) is valid CEL) but fails at runtime
		// for any non-numeric app.
		erroring := rules.RuleConfig{Name: "boom", Resource: "query", Action: "log", When: "int(app) > 0"}

		It("surfaces them per resource instead of treating them as no match", func() {
			res := rules.Preview(compile(erroring, false), snap)
			Expect(res.Matches).To(BeEmpty())
			Expect(res.ErrorCount).To(Equal(3))
			Expect(res.Errors).To(HaveLen(3))
			Expect(res.Errors[0].PID).To(Equal(1))
			Expect(res.Errors[0].Message).NotTo(BeEmpty())
		})

		It("still reports matches for resources that evaluate cleanly", func() {
			cfg := rules.RuleConfig{Name: "mixed", Resource: "query", Action: "log", When: "int(app) > 0"}
			s := rules.Snapshot{Queries: []client.Query{
				mkQuery(1, "u", "42", "active", 0, ""),
				mkQuery(2, "u", "web", "active", 0, ""),
			}}
			res := rules.Preview(compile(cfg, false), s)
			Expect(pids(res.Matches)).To(Equal([]int{1}))
			Expect(res.ErrorCount).To(Equal(1))
			Expect(res.Errors[0].PID).To(Equal(2))
		})

		It("caps stored samples but counts every error", func() {
			qs := make([]client.Query, rules.MaxPreviewErrors+15)
			for i := range qs {
				qs[i] = mkQuery(i+1, "u", "web", "active", 0, "")
			}
			res := rules.Preview(compile(erroring, false), rules.Snapshot{Queries: qs})
			Expect(res.ErrorCount).To(Equal(len(qs)))
			Expect(res.Errors).To(HaveLen(rules.MaxPreviewErrors))
		})

		It("is silently swallowed by the engine today (documents the contrast)", func() {
			engine := rules.NewEngine([]rules.Rule{compile(rules.RuleConfig{
				Name: "boom", Resource: "query", Action: "log", DryRun: true, When: "int(app) > 0"}, false)},
				nil, rules.WithRetention(time.Minute, 10))
			engine.Evaluate(context.Background(), snap)
			Expect(engine.RecentViolations()).To(BeEmpty())
		})
	})

	It("reports a rule with no compiled program as an error rather than panicking", func() {
		res := rules.Preview(rules.Rule{Name: "x", Resource: rules.ResourceQuery}, snap)
		Expect(res.ErrorCount).To(Equal(1))
	})

	It("stops early when its context is canceled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		qs := make([]client.Query, 1000)
		for i := range qs {
			qs[i] = mkQuery(i+1, "u", "a", "active", 0, "")
		}
		res, err := rules.PreviewContext(ctx, compile(rules.RuleConfig{Name: "q", Resource: "query", Action: "log", When: "true"}, false),
			rules.Snapshot{Queries: qs})
		Expect(err).To(MatchError(context.Canceled))
		Expect(res.Evaluated).To(BeNumerically("<", len(qs)))
	})

	Describe("CompileWhen", func() {
		It("returns the raw CEL error without a rule-name prefix", func() {
			_, err := rules.CompileWhen(rules.ResourceQuery, "nope > 1")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring("rule "))
		})
		It("rejects non-bool expressions and unknown resources", func() {
			_, err := rules.CompileWhen(rules.ResourceQuery, "pid + 1")
			Expect(err).To(HaveOccurred())
			_, err = rules.CompileWhen("bogus", "true")
			Expect(err).To(HaveOccurred())
		})
		It("compiles a valid expression", func() {
			prg, err := rules.CompileWhen(rules.ResourceLock, "wait_duration > duration('1s')")
			Expect(err).NotTo(HaveOccurred())
			Expect(prg).NotTo(BeNil())
		})
	})
})

// Preview and the engine must select exactly the same resources: Preview is
// only trustworthy if "would match" means "will be acted on".
var _ = Describe("Preview/Engine parity", func() {
	// A deterministic, varied snapshot, large enough to hit several branches.
	buildSnap := func() rules.Snapshot {
		var s rules.Snapshot
		states := []string{"active", "idle", "idle in transaction"}
		apps := []string{"web", "batch", "42", ""}
		for i := 1; i <= 60; i++ {
			s.Queries = append(s.Queries, mkQuery(i, fmt.Sprintf("u%d", i%4), apps[i%len(apps)], states[i%len(states)],
				time.Duration(i)*time.Second, fmt.Sprintf("SELECT %d", i)))
		}
		for i := 1; i <= 40; i++ {
			s.Transactions = append(s.Transactions, mkTxn(100+i, apps[i%len(apps)], states[i%len(states)],
				time.Duration(i)*10*time.Second, i%5))
		}
		for i := 1; i <= 25; i++ {
			s.Locks = append(s.Locks, mkLock(200+i, 300+i%3, time.Duration(i)*time.Second))
		}
		return s
	}

	cfgs := []rules.RuleConfig{
		{Name: "q-slow", Resource: "query", Action: "log", DryRun: true, When: "duration > duration('30s') && state == 'active'"},
		{Name: "q-app", Resource: "query", Action: "log", DryRun: true, When: "app.startsWith('b') || user == 'u3'"},
		{Name: "q-text", Resource: "query", Action: "log", DryRun: true, When: "query.contains('SELECT 1')"},
		{Name: "q-err", Resource: "query", Action: "log", DryRun: true, When: "int(app) > 0"},
		{Name: "q-all", Resource: "query", Action: "log", DryRun: true, When: "true"},
		{Name: "t-idle", Resource: "transaction", Action: "log", DryRun: true, When: "state == 'idle in transaction' && xact_duration > duration('1m')"},
		{Name: "t-locks", Resource: "transaction", Action: "log", DryRun: true, When: "lock_count >= 3 || query_duration > duration('1s')"},
		{Name: "l-wait", Resource: "lock", Action: "log", DryRun: true, When: "wait_duration > duration('10s') && mode == 'AccessExclusiveLock'"},
		{Name: "l-none", Resource: "lock", Action: "log", DryRun: true, When: "lock_type == 'tuple'"},
	}

	It("matches the same resources as Engine.Evaluate for every rule", func() {
		snap := buildSnap()
		compiled := make([]rules.Rule, len(cfgs))
		for i, c := range cfgs {
			compiled[i] = compile(c, false)
		}
		// Nil database: every rule is dry-run, so an accidental action would panic.
		engine := rules.NewEngine(compiled, nil, rules.WithRetention(time.Minute, 10_000))
		engine.Evaluate(context.Background(), snap)

		byRule := map[string][]int{}
		for _, v := range engine.RecentViolations() {
			byRule[v.RuleName] = append(byRule[v.RuleName], v.Target.Backend.PID)
		}
		for _, r := range compiled {
			want := byRule[r.Name]
			slices.Sort(want)
			got := pids(rules.Preview(r, snap).Matches)
			if len(want) == 0 {
				want = []int{}
			}
			Expect(got).To(Equal(want), "rule %s", r.Name)
		}
		// Guard against a vacuous pass.
		Expect(byRule["q-slow"]).NotTo(BeEmpty())
		Expect(byRule["t-idle"]).NotTo(BeEmpty())
		Expect(byRule["l-wait"]).NotTo(BeEmpty())
		Expect(byRule).NotTo(HaveKey("l-none"))
	})
})

// Preview and `rules test` must not be able to signal a backend. The compiler
// enforces the type-level half (rules.Source has no signal methods); this
// checks the source of the rules package's read-only files.
var _ = Describe("Preview safety", func() {
	It("preview.go and source.go reference no executor, engine or signaling call", func() {
		forbidden := []string{"Execute", "TerminateBackend", "CancelQuery", "NewEngine", "Executor", "Action", "Pool"}
		for _, file := range []string{"preview.go", "source.go"} {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, nil, 0)
			Expect(err).NotTo(HaveOccurred())
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					Expect(forbidden).NotTo(ContainElement(id.Name), "%s references %s", file, id.Name)
				}
				return true
			})
			for _, imp := range f.Imports {
				Expect(imp.Path.Value).NotTo(ContainSubstring("pgx"), file)
			}
		}
	})
})
