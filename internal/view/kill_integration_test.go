package view

import (
	"context"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// The confirmation flow against a real server: what is shown when the dialog
// opens is what is signaled, and a session that has moved on by the time the
// user answers is left alone. No assertion looks at server error text, which
// differs between the PostgreSQL versions CI runs.
var _ = Describe("Confirmed kills against PostgreSQL", Label("integration"), Ordered, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
		admin    *pgx.Conn
		guards   *rules.Guards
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
		database, err = client.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)
		admin, err = pgtest.Client(ctx, tmp.DSN, pgtest.UniqueName("kill_admin"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = admin.Close(context.Background()) })
		guards = rules.NewGuards(rules.DefaultSafety(), database)
		guards.Refresh(ctx)
	})

	var (
		sig    Signaler
		host   *fakeHost
		killer *Killer
		got    []KillOutcome
	)
	BeforeEach(func() {
		sig, host = database, newFakeHost()
		killer = NewKiller(sig, guards, host, true)
		got = nil
	})
	done := func(o KillOutcome) { got = append(got, o) }

	// plainRole is a login role that is not a superuser, so the default
	// guards let a session of it be signaled.
	plainRole := func() string {
		GinkgoHelper()
		dsn, err := tmp.CreateRole(ctx, "victim")
		Expect(err).NotTo(HaveOccurred())
		// The guards cache pg_roles, and a role created after the last load is
		// refused until it reloads; start from a fresh cache.
		guards = rules.NewGuards(rules.DefaultSafety(), database)
		guards.Refresh(ctx)
		killer = NewKiller(sig, guards, host, killer.confirm)
		return dsn
	}
	connect := func(dsn string) (*pgx.Conn, int) {
		GinkgoHelper()
		c, err := pgtest.Client(ctx, dsn, pgtest.UniqueName("kill_app"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = c.Close(context.Background()) })
		return c, int(c.PgConn().PID())
	}
	queryOf := func(d *client.DB, pid int) (client.Query, bool) {
		qs, err := d.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
		for _, q := range qs {
			if q.PID == pid && q.State == "active" && strings.Contains(q.QueryText, "pg_sleep") {
				return q, true
			}
		}
		return client.Query{}, false
	}
	sleepingQuery := func(d *client.DB, pid int) client.Query {
		GinkgoHelper()
		var q client.Query
		Eventually(func() bool {
			var ok bool
			q, ok = queryOf(d, pid)
			return ok
		}).WithTimeout(10 * time.Second).Should(BeTrue())
		return q
	}
	exists := func(pid int) bool {
		GinkgoHelper()
		var n int
		Expect(admin.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", pid).Scan(&n)).To(Succeed())
		return n == 1
	}
	// rawCancel cancels pid's query outside of tusk, to move a session on.
	rawCancel := func(pid int) {
		GinkgoHelper()
		_, err := admin.Exec(ctx, "SELECT pg_cancel_backend($1)", pid)
		Expect(err).NotTo(HaveOccurred())
	}

	It("signals nothing when the query finished and a new statement replaced it before the answer", func() {
		c, pid := connect(plainRole())
		first := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		q1 := sleepingQuery(database, pid)

		req, err := CancelQueryRequest(q1)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done) // the user presses c: the dialog opens on q1
		Expect(host.opened).To(Equal(1))

		// While the dialog is open q1 ends and the pooled session starts q2.
		rawCancel(pid)
		Eventually(first).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
		second := pgtest.Background(ctx, c, "SELECT pg_sleep(3)")
		Eventually(func() time.Time {
			q2, ok := queryOf(database, pid)
			if !ok {
				return time.Time{}
			}
			return q2.QueryStart
		}).WithTimeout(10 * time.Second).Should(And(Not(BeZero()), Not(Equal(q1.QueryStart))))

		host.press(char('y'))
		host.drain()

		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillGone))
		Expect(got[0].Message).To(ContainSubstring("session or query has ended"))
		// q2 was not canceled: it runs to completion without an error.
		Eventually(second).WithTimeout(15 * time.Second).Should(Receive(BeNil()))
		var one int
		Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
	})

	It("cancels the query it was opened on, and leaves the session connected", func() {
		c, pid := connect(plainRole())
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		q := sleepingQuery(database, pid)

		req, err := CancelQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)
		host.press(char('y'))
		host.drain()

		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillSent))
		Eventually(running).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
		var one int
		Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
	})

	It("ends the session on a confirmed terminate", func() {
		c, pid := connect(plainRole())
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		q := sleepingQuery(database, pid)

		req, err := TerminateQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)
		host.press(key(tcell.KeyTab)) // move to Yes
		host.press(key(tcell.KeyEnter))
		host.drain()

		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillSent))
		Eventually(running).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
		Eventually(func() bool { return exists(pid) }).WithTimeout(5 * time.Second).Should(BeFalse())
	})

	It("leaves the session alone when the dialog is dismissed or Enter is pressed on the default", func() {
		c, pid := connect(plainRole())
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		DeferCleanup(func() { rawCancel(pid); <-running })
		q := sleepingQuery(database, pid)

		req, err := TerminateQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		for _, ev := range []string{"enter", "n", "esc"} {
			killer.Request(req, done)
			switch ev {
			case "enter":
				host.press(key(tcell.KeyEnter))
			case "n":
				host.press(char('n'))
			case "esc":
				host.press(key(tcell.KeyEscape))
			}
		}
		Consistently(running).WithTimeout(time.Second).ShouldNot(Receive())
		Expect(exists(pid)).To(BeTrue())
		Expect(got).To(BeEmpty())
	})

	It("pins a terminate from a transaction row to that transaction", func() {
		c, pid := connect(plainRole())
		_, err := c.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		txnOf := func() client.Transaction {
			ts, err := database.GetTransactions(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, t := range ts {
				if t.PID == pid {
					return t
				}
			}
			return client.Transaction{}
		}
		Eventually(func() int { return txnOf().PID }).Should(Equal(pid))
		t1 := txnOf()

		req, err := TerminateTransactionRequest(t1)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)

		_, err = c.Exec(ctx, "COMMIT; BEGIN; SELECT 2") // the next transaction on the same backend
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() time.Time { return txnOf().XactStart }).ShouldNot(Equal(t1.XactStart))

		host.press(char('y'))
		host.drain()
		Expect(got[0].Kind).To(Equal(KillGone))
		var one int
		Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
	})

	It("terminates the blocker of a lock row, not the blocked session", func() {
		_, err := admin.Exec(ctx, "CREATE TABLE IF NOT EXISTS kill_locks (id int); GRANT ALL ON kill_locks TO PUBLIC")
		Expect(err).NotTo(HaveOccurred())
		dsn := plainRole()
		blocker, blockerPID := connect(dsn)
		blocked, blockedPID := connect(dsn)
		_, err = blocker.Exec(ctx, "BEGIN; LOCK TABLE kill_locks IN ACCESS EXCLUSIVE MODE")
		Expect(err).NotTo(HaveOccurred())
		waiting := pgtest.Background(ctx, blocked, "SELECT count(*) FROM kill_locks")

		var l client.Lock
		Eventually(func() bool {
			ls, err := database.GetLocks(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, x := range ls {
				if x.BlockingPID == blockerPID && x.BlockedPID == blockedPID {
					l = x
					return true
				}
			}
			return false
		}).WithTimeout(10 * time.Second).Should(BeTrue())

		req, err := TerminateBlockerRequest(l)
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Target.Backend.PID).To(Equal(blockerPID))
		killer.Request(req, done)
		host.press(char('y'))
		host.drain()

		Expect(got[0].Kind).To(Equal(KillSent))
		Eventually(func() bool { return exists(blockerPID) }).WithTimeout(5 * time.Second).Should(BeFalse())
		Eventually(waiting).WithTimeout(10 * time.Second).Should(Receive(BeNil())) // unblocked
		Expect(exists(blockedPID)).To(BeTrue())
	})

	It("does not terminate a session that moved on from the query a terminate dialog showed", func() {
		c, pid := connect(plainRole())
		first := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		q1 := sleepingQuery(database, pid)

		req, err := TerminateQueryRequest(q1)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done) // the dialog is open on q1

		rawCancel(pid)
		Eventually(first).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
		second := pgtest.Background(ctx, c, "SELECT pg_sleep(3)")
		Eventually(func() time.Time {
			q2, ok := queryOf(database, pid)
			if !ok {
				return time.Time{}
			}
			return q2.QueryStart
		}).WithTimeout(10 * time.Second).Should(And(Not(BeZero()), Not(Equal(q1.QueryStart))))

		host.press(char('y'))
		host.drain()
		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillGone))
		Expect(exists(pid)).To(BeTrue())
		Eventually(second).WithTimeout(15 * time.Second).Should(Receive(BeNil()))
		var one int
		Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
	})

	It("does not terminate a blocker that has begun another transaction since the lock row was drawn", func() {
		_, err := admin.Exec(ctx, "CREATE TABLE IF NOT EXISTS kill_locks (id int); GRANT ALL ON kill_locks TO PUBLIC")
		Expect(err).NotTo(HaveOccurred())
		dsn := plainRole()
		blocker, blockerPID := connect(dsn)
		blocked, blockedPID := connect(dsn)
		_, err = blocker.Exec(ctx, "BEGIN; LOCK TABLE kill_locks IN ACCESS EXCLUSIVE MODE")
		Expect(err).NotTo(HaveOccurred())
		waiting := pgtest.Background(ctx, blocked, "SELECT count(*) FROM kill_locks")

		var l client.Lock
		Eventually(func() bool {
			ls, err := database.GetLocks(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, x := range ls {
				if x.BlockingPID == blockerPID && x.BlockedPID == blockedPID {
					l = x
					return true
				}
			}
			return false
		}).WithTimeout(10 * time.Second).Should(BeTrue())
		Expect(l.BlockingXactStart.IsZero()).To(BeFalse())

		req, err := TerminateBlockerRequest(l) // a static row, as the lock detail view holds it
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)

		_, err = blocker.Exec(ctx, "COMMIT; BEGIN; SELECT 1") // a new transaction, same backend
		Expect(err).NotTo(HaveOccurred())
		Eventually(waiting).WithTimeout(10 * time.Second).Should(Receive(BeNil()))

		host.press(char('y'))
		host.drain()
		Expect(got[0].Kind).To(Equal(KillGone))
		Expect(exists(blockerPID)).To(BeTrue())
		var one int
		Expect(blocker.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
	})

	It("refuses a session that took a protected application_name while the dialog was open", func() {
		dsn := plainRole()
		guards = rules.NewGuards(rules.Safety{Superusers: true, Replication: true, Apps: []string{"pg_dump*"}}, database)
		guards.Refresh(ctx)
		killer = NewKiller(sig, guards, host, true)

		c, pid := connect(dsn)
		_, err := c.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		var t client.Transaction
		Eventually(func() bool {
			ts, err := database.GetTransactions(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, x := range ts {
				if x.PID == pid {
					t = x
					return true
				}
			}
			return false
		}).Should(BeTrue())

		req, err := TerminateTransactionRequest(t)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)
		Expect(host.opened).To(Equal(1)) // allowed under the name it had

		_, err = c.Exec(ctx, "SET application_name = 'pg_dump_nightly'")
		Expect(err).NotTo(HaveOccurred())
		host.press(char('y'))
		host.drain()

		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillGuarded))
		Expect(got[0].Message).To(ContainSubstring("protect.apps"))
		Expect(exists(pid)).To(BeTrue())
	})

	It("refuses a protected superuser session with the guard named, and the session is untouched", func() {
		c, pid := connect(tmp.DSN) // the admin role: a superuser
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		DeferCleanup(func() { rawCancel(pid); <-running })
		q := sleepingQuery(database, pid)

		for _, build := range []func(client.Query) (KillRequest, error){CancelQueryRequest, TerminateQueryRequest} {
			req, err := build(q)
			Expect(err).NotTo(HaveOccurred())
			killer.Request(req, done)
		}
		Expect(host.opened).To(BeZero())
		Expect(got).To(HaveLen(2))
		for _, o := range got {
			Expect(o.Kind).To(Equal(KillRefused))
			Expect(o.Message).To(ContainSubstring("protect.superusers"))
		}
		Consistently(running).WithTimeout(time.Second).ShouldNot(Receive())
		Expect(exists(pid)).To(BeTrue())
	})

	It("is enforced at signal time too, when the guards were not consulted", func() {
		c, pid := connect(tmp.DSN)
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		DeferCleanup(func() { rawCancel(pid); <-running })
		q := sleepingQuery(database, pid)

		req, err := TerminateQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		req.Target.Guard = guards.SignalGuard()
		err = database.TerminateBackendByID(ctx, req.Target)
		Expect(err).To(MatchError(client.ErrGuarded))
		Expect(Classify(req, err).Kind).To(Equal(KillGuarded))
		Expect(exists(pid)).To(BeTrue())
	})

	It("skips the dialog with confirm_kills: false, but not the guards", func() {
		killer = NewKiller(sig, guards, host, false)
		c, pid := connect(plainRole())
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		q := sleepingQuery(database, pid)

		req, err := CancelQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		killer.Request(req, done)
		Expect(host.opened).To(BeZero())
		host.drain()
		Expect(got[0].Kind).To(Equal(KillSent))
		Eventually(running).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
	})

	It("reports insufficient privilege by SQLSTATE when the monitoring role may not signal", func() {
		// pg_read_all_stats shows the identity, but without pg_signal_backend
		// the server refuses the signal.
		victimDSN := plainRole()
		monDSN, err := tmp.CreateRole(ctx, "mon", "pg_read_all_stats")
		Expect(err).NotTo(HaveOccurred())
		mon, err := client.New(monDSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(mon.Close)
		monGuards := rules.NewGuards(rules.DefaultSafety(), mon)
		monGuards.Refresh(ctx)
		monKiller := NewKiller(mon, monGuards, host, false)

		c, pid := connect(victimDSN)
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		DeferCleanup(func() { rawCancel(pid); <-running })
		q := sleepingQuery(mon, pid)

		req, err := CancelQueryRequest(q)
		Expect(err).NotTo(HaveOccurred())
		monKiller.Request(req, done)
		host.drain()
		Expect(got).To(HaveLen(1))
		Expect(got[0].Kind).To(Equal(KillNoPrivilege))
		Expect(client.IsInsufficientPrivilege(got[0].Err)).To(BeTrue())
		Expect(exists(pid)).To(BeTrue())
	})

	It("reports a role that cannot see the session's identity as unverifiable", func() {
		monDSN, err := tmp.CreateRole(ctx, "blind")
		Expect(err).NotTo(HaveOccurred())
		mon, err := client.New(monDSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(mon.Close)

		c, pid := connect(plainRole())
		running := pgtest.Background(ctx, c, "SELECT pg_sleep(60)")
		DeferCleanup(func() { rawCancel(pid); <-running })
		Eventually(func() bool { _, ok := queryOf(database, pid); return ok }).WithTimeout(10 * time.Second).Should(BeTrue())

		// Another user's session is hidden from this role, but its row exists
		// with zeroed start times: the request is refused before any dialog.
		qs, err := mon.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
		found := false
		for _, q := range qs {
			if q.PID == pid {
				found = true
				_, err := CancelQueryRequest(q)
				Expect(err).To(MatchError(ContainSubstring("pg_read_all_stats")))
			}
		}
		Expect(found).To(BeTrue())
	})
})
