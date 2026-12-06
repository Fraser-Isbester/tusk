package rules_test

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// End-to-end remediation: live snapshot -> CEL match -> action against the
// real backend. Every rule is scoped to a unique application_name so a shared
// test server's other sessions can never be canceled or terminated.
var _ = Describe("Engine against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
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

	client := func(app string) (*pgx.Conn, int) {
		conn, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		return conn, int(conn.PgConn().PID())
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

	engineFor := func(cfg rules.RuleConfig) *rules.Engine {
		built, err := rules.BuildRules([]rules.RuleConfig{cfg}, false)
		Expect(err).NotTo(HaveOccurred())
		return rules.NewEngine(built, database, 5*time.Minute, 100)
	}

	// sleeping starts a long pg_sleep on a fresh session and waits until tusk sees it.
	sleeping := func(app string) (int, <-chan error) {
		c, pid := client(app)
		done := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
		DeferCleanup(func() { _ = database.CancelQuery(context.Background(), pid); <-done })
		Eventually(func() ([]db.Query, error) { return database.GetActiveQueries(ctx) }).
			WithTimeout(5 * time.Second).
			Should(ContainElement(And(HaveField("PID", pid), HaveField("WaitEvent", "PgSleep"))))
		return pid, done
	}

	sqlState := func(err error) string {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return pgErr.Code
		}
		return ""
	}

	It("cancels a matching long-running query", func() {
		app := pgtest.UniqueName("rule_cancel")
		pid, done := sleeping(app)
		engine := engineFor(rules.RuleConfig{
			Name: "long", Resource: "query", Action: "cancel",
			When: "app == '" + app + "' && state == 'active' && duration > duration('1ms')",
		})

		engine.Evaluate(ctx, snapshot())

		var err error
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(&err))
		Expect(sqlState(err)).To(Equal("57014"))
		v := engine.ViolatedPIDs()[pid]
		Expect(eventKinds(v)).To(Equal([]rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventSent}))
	})

	It("terminates an idle-in-transaction session", func() {
		app := pgtest.UniqueName("rule_term")
		c, pid := client(app)
		_, err := c.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())

		engine := engineFor(rules.RuleConfig{
			Name: "idle-tx", Resource: "transaction", Action: "terminate",
			When: "app == '" + app + "' && state == 'idle in transaction'",
		})
		Eventually(func() map[int]rules.Violation {
			engine.Evaluate(ctx, snapshot())
			return engine.ViolatedPIDs()
		}).WithTimeout(5 * time.Second).Should(HaveKey(pid))

		Eventually(func() ([]db.Transaction, error) { return database.GetTransactions(ctx) }).
			WithTimeout(5 * time.Second).Should(Not(ContainElement(HaveField("PID", pid))))
		_, err = c.Exec(ctx, "SELECT 1")
		Expect(err).To(HaveOccurred())

		// Next tick the backend is gone, so the violation closes.
		engine.Evaluate(ctx, snapshot())
		Expect(engine.ViolatedPIDs()).NotTo(HaveKey(pid))
		Expect(engine.RecentViolations()[0].LastEvent().Kind).To(Equal(rules.EventClosed))
	})

	It("leaves a matching query running under dry-run, until manually actioned", func() {
		app := pgtest.UniqueName("rule_dry")
		pid, done := sleeping(app)
		engine := engineFor(rules.RuleConfig{
			Name: "copilot", Resource: "query", Action: "cancel", DryRun: true,
			When: "app == '" + app + "' && state == 'active'",
		})

		engine.Evaluate(ctx, snapshot())
		Expect(engine.ViolatedPIDs()).To(HaveKey(pid))
		Consistently(done).WithTimeout(500 * time.Millisecond).ShouldNot(Receive())

		Expect(engine.ManualAction(engine.ViolatedPIDs()[pid].ID())).To(Equal("executed cancel on PID " + strconv.Itoa(pid)))
		var err error
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(&err))
		Expect(sqlState(err)).To(Equal("57014"))
	})

	It("skips the action when the PID is live but belongs to a different backend", func() {
		app := pgtest.UniqueName("rule_reuse")
		pid, done := sleeping(app)
		engine := engineFor(rules.RuleConfig{
			Name: "long", Resource: "query", Action: "cancel",
			When: "app == '" + app + "' && state == 'active'",
		})
		// The snapshot says PID pid started earlier than the live backend did,
		// as if the PID had been reused between snapshot and action.
		snap := snapshot()
		for i := range snap.Queries {
			if snap.Queries[i].PID == pid {
				snap.Queries[i].BackendStart = snap.Queries[i].BackendStart.Add(-time.Hour)
			}
		}

		engine.Evaluate(ctx, snap)

		Consistently(done).WithTimeout(500 * time.Millisecond).ShouldNot(Receive())
		v := engine.RecentViolations()
		Expect(v).To(HaveLen(1))
		Expect(v[0].LastEvent().Kind).To(Equal(rules.EventSkipped))
		Expect(v[0].LastEvent().Message).To(ContainSubstring("gone or was reused"))
		Expect(eventKinds(v[0])).NotTo(ContainElement(rules.EventSent))
	})

	It("reports a gone backend on manual action instead of signaling", func() {
		app := pgtest.UniqueName("rule_manual_gone")
		pid, done := sleeping(app)
		engine := engineFor(rules.RuleConfig{
			Name: "copilot", Resource: "query", Action: "cancel", DryRun: true,
			When: "app == '" + app + "' && state == 'active'",
		})
		engine.Evaluate(ctx, snapshot())
		vid := engine.ViolatedPIDs()[pid].ID()
		id := engine.ViolatedPIDs()[pid].Target

		// The backend exits after the violation was recorded.
		Expect(database.TerminateBackendByID(ctx, id)).To(Succeed())
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive())
		// The client sees the FATAL before the backend finishes exiting; wait
		// until it has left pg_stat_activity.
		Eventually(func() ([]db.Query, error) { return database.GetActiveQueries(ctx) }).
			WithTimeout(5 * time.Second).ShouldNot(ContainElement(HaveField("PID", pid)))

		msg := engine.ManualAction(vid)
		Expect(msg).To(ContainSubstring("action skipped"))
		Expect(msg).To(ContainSubstring("PID " + strconv.Itoa(pid)))
		last := engine.RecentViolations()[0].LastEvent()
		Expect(last.Kind).To(Equal(rules.EventSkipped))
		Expect(last.Message).To(Equal(msg))
	})

	It("records a skipped action for a PID that is not a backend", func() {
		engine := engineFor(rules.RuleConfig{Name: "ghost", Resource: "query", When: "true", Action: "terminate"})
		now := time.Now()
		q := activeQuery(2147483000)
		q.BackendStart, q.QueryStart = now, now
		engine.Evaluate(ctx, rules.Snapshot{Queries: []db.Query{q}})

		v := engine.RecentViolations()
		Expect(v).To(HaveLen(1))
		Expect(v[0].LastEvent().Kind).To(Equal(rules.EventSkipped))
		Expect(v[0].LastEvent().Message).To(ContainSubstring("gone or was reused"))
	})

	It("never signals a session whose transaction ended, even after a new one began on the same backend", func() {
		app := pgtest.UniqueName("rule_t1t2")
		c, pid := client(app)
		_, err := c.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		// Manual-only (dry-run), so the T1 violation outlives T1 as in a real copilot flow.
		engine := engineFor(rules.RuleConfig{
			Name: "copilot", Resource: "transaction", Action: "terminate", DryRun: true,
			When: "app == '" + app + "'",
		})
		engine.Evaluate(ctx, snapshot())
		t1 := engine.ViolatedPIDs()[pid]
		Expect(t1.ID()).NotTo(BeZero())

		_, err = c.Exec(ctx, "COMMIT; BEGIN; SELECT 2") // T2, same backend
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() (time.Time, error) {
			txns, err := database.GetTransactions(ctx)
			for _, t := range txns {
				if t.PID == pid {
					return t.XactStart, err
				}
			}
			return time.Time{}, err
		}).WithTimeout(5 * time.Second).ShouldNot(Equal(t1.Target.Start))

		Expect(engine.ManualAction(t1.ID())).To(ContainSubstring("action skipped"))
		var one int
		Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed()) // T2's session survives

		engine.Evaluate(ctx, snapshot()) // T1's violation closes; T2 gets its own
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(2))
		Expect(vs[1].Active).To(BeFalse())
		Expect(vs[0].Active).To(BeTrue())
	})

	It("never cancels a newer query on the same backend as the one that violated", func() {
		app := pgtest.UniqueName("rule_q1q2")
		c, pid := client(app)
		first := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
		DeferCleanup(func() {
			_ = database.CancelQuery(context.Background(), pid)
			for range first {
			}
		})
		sleepStart := func() time.Time {
			qs, _ := database.GetActiveQueries(ctx)
			for _, q := range qs {
				if q.PID == pid && q.WaitEvent == "PgSleep" {
					return q.QueryStart
				}
			}
			return time.Time{}
		}
		Eventually(sleepStart).WithTimeout(5 * time.Second).ShouldNot(BeZero())
		q1Start := sleepStart()
		engine := engineFor(rules.RuleConfig{
			Name: "copilot", Resource: "query", Action: "cancel", DryRun: true,
			When: "app == '" + app + "' && state == 'active'",
		})
		engine.Evaluate(ctx, snapshot())
		q1 := engine.ViolatedPIDs()[pid]

		Expect(database.CancelQuery(ctx, pid)).To(Succeed()) // query 1 ends
		Eventually(first).WithTimeout(5 * time.Second).Should(Receive())
		second := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
		DeferCleanup(func() {
			_ = database.CancelQuery(context.Background(), pid)
			for range second {
			}
		})
		Eventually(sleepStart).WithTimeout(5 * time.Second).Should(And(Not(BeZero()), Not(Equal(q1Start))))

		Expect(engine.ManualAction(q1.ID())).To(ContainSubstring("action skipped"))
		Consistently(second).WithTimeout(500 * time.Millisecond).ShouldNot(Receive())
	})

	It("does not signal the waiter of a lock violation that closed when the holder committed", func() {
		holderApp, waiterApp := pgtest.UniqueName("rule_lk_holder"), pgtest.UniqueName("rule_lk_waiter")
		holder, _ := client(holderApp)
		waiter, _ := client(waiterApp)
		_, err := holder.Exec(ctx, "CREATE TABLE IF NOT EXISTS lk_t (id int)")
		Expect(err).NotTo(HaveOccurred())
		_, err = holder.Exec(ctx, "BEGIN; LOCK TABLE lk_t IN ACCESS EXCLUSIVE MODE")
		Expect(err).NotTo(HaveOccurred())
		done := pgtest.Background(ctx, waiter, "SELECT count(*) FROM lk_t")

		engine := engineFor(rules.RuleConfig{
			Name: "copilot", Resource: "lock", Action: "terminate", DryRun: true,
			When: "blocked_app == '" + waiterApp + "'",
		})
		Eventually(func() int {
			engine.Evaluate(ctx, snapshot())
			return len(engine.RecentViolations())
		}).WithTimeout(10 * time.Second).Should(Equal(1))
		id := engine.RecentViolations()[0].ID()

		_, err = holder.Exec(ctx, "COMMIT")
		Expect(err).NotTo(HaveOccurred())
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(BeNil()))
		engine.Evaluate(ctx, snapshot()) // no longer blocked: the violation closes
		Expect(engine.RecentViolations()[0].Active).To(BeFalse())

		Expect(engine.ManualAction(id)).To(ContainSubstring("violation closed"))
		var n int
		Expect(waiter.QueryRow(ctx, "SELECT count(*) FROM lk_t").Scan(&n)).To(Succeed()) // still connected
	})

	Describe("with a restricted monitoring role", func() {
		// victim starts an idle-in-transaction session owned by the (super)user
		// running the suite, which the roles below are not.
		victim := func(app string) (*pgx.Conn, int) {
			c, pid := client(app)
			_, err := c.Exec(ctx, "BEGIN; SELECT 1")
			Expect(err).NotTo(HaveOccurred())
			return c, pid
		}
		engineOn := func(d *db.DB, cfg rules.RuleConfig) *rules.Engine {
			built, err := rules.BuildRules([]rules.RuleConfig{cfg}, false)
			Expect(err).NotTo(HaveOccurred())
			return rules.NewEngine(built, d, 5*time.Minute, 100)
		}

		It("records an error, not a skip, when Postgres denies the signal", func() {
			// Can see backend_start (pg_read_all_stats) but may not terminate a
			// superuser's backend, so the verified signal reaches Postgres and fails.
			dsn, err := tmp.CreateRole(ctx, "tusk_mon", "pg_read_all_stats", "pg_signal_backend")
			Expect(err).NotTo(HaveOccurred())
			mon, err := db.New(dsn)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(mon.Close)

			app := pgtest.UniqueName("rule_denied")
			c, _ := victim(app)
			engine := engineOn(mon, rules.RuleConfig{
				Name: "kill", Resource: "transaction", Action: "terminate", When: "app == '" + app + "'",
			})
			engine.Evaluate(ctx, snapshot())

			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(1))
			Expect(vs[0].LastEvent().Kind).To(Equal(rules.EventError))
			// Message text differs across Postgres versions; the SQLSTATE does not.
			Expect(vs[0].LastEvent().Message).To(ContainSubstring("SQLSTATE 42501"))
			var one int
			Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
		})

		It("skips with a privilege hint, and signals nothing, when start times are hidden", func() {
			dsn, err := tmp.CreateRole(ctx, "tusk_blind", "pg_signal_backend")
			Expect(err).NotTo(HaveOccurred())
			blind, err := db.New(dsn)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(blind.Close)

			c, pid := victim(pgtest.UniqueName("rule_blind"))
			// Fetch as the blind role: it sees the session, but with no backend_start.
			qs, err := blind.GetActiveQueries(ctx)
			Expect(err).NotTo(HaveOccurred())
			engine := engineOn(blind, rules.RuleConfig{
				Name: "kill", Resource: "query", Action: "terminate", When: "pid == " + strconv.Itoa(pid),
			})
			engine.Evaluate(ctx, rules.Snapshot{Queries: qs})

			vs := engine.RecentViolations()
			Expect(vs).To(HaveLen(1))
			Expect(vs[0].LastEvent().Kind).To(Equal(rules.EventSkipped))
			Expect(vs[0].LastEvent().Message).To(ContainSubstring("pg_read_all_stats"))
			Expect(vs[0].LastEvent().Message).NotTo(ContainSubstring("1970"))
			var one int
			Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
		})
	})
})
