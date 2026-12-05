package rules_test

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// The blast-radius guards against a real server. The rules here match far
// more than the sessions the specs own (every non-client backend on the
// server, which the backend_type guard must keep safe), so the client sessions
// they can reach are scoped to this suite's temporary database.
var _ = Describe("Blast radius against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *db.DB
	)

	BeforeAll(func() {
		ctx = context.Background()
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		var err error
		tmp, err = pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })
		database, err = db.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)
	})

	connect := func(dsn, app string) (*pgx.Conn, int) {
		GinkgoHelper()
		conn, err := pgtest.Client(ctx, dsn, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		// A query-scoped target needs a query_start, which a session that
		// has run nothing does not have.
		_, err = conn.Exec(ctx, "SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		return conn, int(conn.PgConn().PID())
	}

	// role creates a plain login role and returns its name and a DSN as it.
	role := func(prefix string) (string, string) {
		GinkgoHelper()
		dsn, err := tmp.CreateRole(ctx, prefix)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := pgx.ParseConfig(dsn)
		Expect(err).NotTo(HaveOccurred())
		return cfg.User, dsn
	}

	snapshot := func() rules.Snapshot {
		GinkgoHelper()
		qs, err := database.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
		txns, err := database.GetTransactions(ctx)
		Expect(err).NotTo(HaveOccurred())
		locks, err := database.GetLocks(ctx)
		Expect(err).NotTo(HaveOccurred())
		return rules.Snapshot{Queries: qs, Transactions: txns, Locks: locks}
	}

	engineFor := func(when string, safety rules.Safety) *rules.Engine {
		GinkgoHelper()
		built, err := rules.BuildRules([]rules.RuleConfig{{Name: "all", Resource: "query", Action: "terminate", When: when}}, false)
		Expect(err).NotTo(HaveOccurred())
		return rules.NewEngine(built, database, rules.WithSafety(safety))
	}

	alive := func(conn *pgx.Conn) bool {
		var one int
		return conn.QueryRow(ctx, "SELECT 1").Scan(&one) == nil
	}

	gone := func(pid int) func() (bool, error) {
		return func() (bool, error) {
			var n int
			err := database.Pool().QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", pid).Scan(&n)
			return n == 0, err
		}
	}

	byPID := func(engine *rules.Engine) map[int]rules.Violation {
		m := map[int]rules.Violation{}
		for _, v := range engine.RecentViolations() {
			m[v.Target.Backend.PID] = v
		}
		return m
	}

	It("reports backend_type, and role attributes, from the server", func() {
		_, dsn := role("bt")
		_, pid := connect(dsn, pgtest.UniqueName("bt_app"))

		qs, err := database.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
		types := make([]string, 0, len(qs))
		for _, q := range qs {
			types = append(types, q.BackendType)
			if q.PID == pid {
				Expect(q.BackendType).To(Equal("client backend"))
			}
		}
		// Every server has a checkpointer, whatever the version.
		Expect(types).To(ContainElement("checkpointer"))
		Expect(types).NotTo(ContainElement(""))

		repl, _ := role("repl")
		_, err = database.Pool().Exec(ctx, "ALTER ROLE "+repl+" REPLICATION")
		Expect(err).NotTo(HaveOccurred())
		roles, err := database.RoleAttributes(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(roles).To(ContainElement(db.RoleAttr{Name: repl, Replication: true}))
		Expect(roles).To(ContainElement(db.RoleAttr{Name: "postgres", Superuser: true, Replication: true}))
	})

	It("recognizes its own pool connections", func() {
		var pid int
		Expect(database.Pool().QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid)).To(Succeed())
		Expect(database.OwnBackend(pid)).To(BeTrue())
		Expect(database.OwnBackend(1)).To(BeFalse())
	})

	It("terminates only the plain client session when a rule matches everything", func() {
		victimRole, victimDSN := role("victim")
		replRole, replDSN := role("replrole")
		_, err := database.Pool().Exec(ctx, "ALTER ROLE "+replRole+" REPLICATION")
		Expect(err).NotTo(HaveOccurred())
		listedRole, listedDSN := role("listed")
		_ = victimRole

		victim, victimPID := connect(victimDSN, pgtest.UniqueName("victim"))
		super, superPID := connect(tmp.DSN, pgtest.UniqueName("super"))
		repl, replPID := connect(replDSN, pgtest.UniqueName("repl"))
		listed, listedPID := connect(listedDSN, pgtest.UniqueName("listed"))
		pgbackrest, pgbackrestPID := connect(victimDSN, "pgbackrest_"+pgtest.UniqueName("x"))

		safety := rules.DefaultSafety()
		safety.Users = []string{listedRole}
		safety.Apps = []string{"pgbackrest*"}
		engine := engineFor("database == '"+tmp.Name+"' || backend_type != 'client backend'", safety)

		engine.Evaluate(ctx, snapshot())

		Eventually(gone(victimPID)).WithTimeout(5 * time.Second).Should(BeTrue())
		Expect(alive(super)).To(BeTrue())
		Expect(alive(repl)).To(BeTrue())
		Expect(alive(listed)).To(BeTrue())
		Expect(alive(pgbackrest)).To(BeTrue())

		vs := byPID(engine)
		Expect(vs[victimPID].Events).To(ContainElement(HaveField("Kind", rules.EventSent)))
		skipped := func(pid int) string {
			GinkgoHelper()
			msgs := eventMessages(vs[pid], rules.EventSkipped)
			Expect(msgs).To(HaveLen(1), "PID %d", pid)
			Expect(eventMessages(vs[pid], rules.EventSent)).To(BeEmpty())
			return msgs[0]
		}
		Expect(skipped(superPID)).To(HavePrefix("action skipped: blocked by guard protect.superusers: "))
		Expect(skipped(replPID)).To(HavePrefix("action skipped: blocked by guard protect.replication: "))
		Expect(skipped(listedPID)).To(HavePrefix("action skipped: blocked by guard protect.users: "))
		Expect(skipped(pgbackrestPID)).To(HavePrefix("action skipped: blocked by guard protect.apps: "))

		// Server processes matched too, and none was signaled.
		nonClient := 0
		for _, v := range vs {
			if v.QuerySnap != nil && v.QuerySnap.BackendType != "client backend" {
				nonClient++
				Expect(v.LastEvent().Message).To(HavePrefix("action skipped: blocked by guard backend_type: "), v.QuerySnap.BackendType)
				Expect(eventMessages(v, rules.EventSent)).To(BeEmpty())
			}
		}
		Expect(nonClient).To(BeNumerically(">", 0))

		// tusk's own pool connections sit in the temp database and matched.
		for pid, v := range vs {
			if database.OwnBackend(pid) {
				Expect(eventMessages(v, rules.EventSent)).To(BeEmpty())
			}
		}
		_ = victim
	})

	It("stops at the per-tick cap with ten matching client sessions, and finishes on later ticks", func() {
		_, dsn := role("capped")
		prefix := pgtest.UniqueName("cap")
		pids := make([]int, 0, 10)
		for i := range 10 {
			_, pid := connect(dsn, fmt.Sprintf("%s_%d", prefix, i))
			pids = append(pids, pid)
		}
		safety := rules.DefaultSafety()
		safety.MaxActionsPerTick = 3
		safety.MaxActionsPerMinute = 0
		engine := engineFor("app.startsWith('"+prefix+"')", safety)

		sent := func() int {
			n := 0
			for _, v := range engine.RecentViolations() {
				if len(eventMessages(v, rules.EventSent)) > 0 {
					n++
				}
			}
			return n
		}
		remaining := func() int {
			var n int
			Expect(database.Pool().QueryRow(ctx,
				"SELECT count(*) FROM pg_stat_activity WHERE application_name LIKE $1", prefix+"%").Scan(&n)).To(Succeed())
			return n
		}

		for tick, want := range []int{3, 6, 9, 10} {
			engine.Evaluate(ctx, snapshot())
			Expect(sent()).To(Equal(want), "after tick %d", tick+1)
			// Let the signaled backends exit so the next tick sees only the rest.
			Eventually(remaining).WithTimeout(5 * time.Second).Should(Equal(10 - want))
		}

		// Each violation suppressed on tick 1 was told why, once.
		suppressed := 0
		for _, v := range engine.RecentViolations() {
			for _, m := range eventMessages(v, rules.EventSkipped) {
				Expect(m).To(HavePrefix("action skipped: blocked by guard max_actions_per_tick: "))
				suppressed++
			}
		}
		Expect(suppressed).To(Equal(7)) // once per suppressed violation, however many ticks it waited
		_ = pids
	})
})
