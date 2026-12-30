package client_test

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// The residual risk of EXPLAIN, pinned with something harmless: planning
// evaluates functions that are not in the statement, and what they do outlives
// the transaction. The functions here take a session advisory lock; a real
// attacker would do something worse, which a read-only transaction would not
// stop either. COPY ... TO PROGRAM is never used here.
const riskLockKey = 7424242

var _ = Describe("Explain: what planning runs", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
		watcher  *pgx.Conn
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

		watcher, err = pgtest.Client(ctx, tmp.DSN, "explain-risk-watcher")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = watcher.Close(context.Background()) })

		// orders is empty on purpose: building the partial index calls its
		// predicate once per row, and the predicate sleeps.
		_, err = watcher.Exec(ctx, `
			CREATE TABLE orders (id int PRIMARY KEY, note text);
			CREATE FUNCTION explain_side() RETURNS boolean LANGUAGE plpgsql VOLATILE AS $f$
			BEGIN
				PERFORM pg_advisory_lock(7424242);   -- session level: survives ROLLBACK
				PERFORM pg_sleep(1.2);               -- long enough to observe
				RETURN true;
			END $f$;
			-- Schema-qualified: since Postgres 17, CREATE INDEX evaluates the
			-- predicate under a restricted search_path, where an unqualified
			-- name in the function body does not resolve.
			CREATE FUNCTION explain_ig() RETURNS boolean LANGUAGE sql IMMUTABLE AS 'SELECT public.explain_side()';
			CREATE INDEX orders_ig ON orders (id) WHERE explain_ig();`)
		Expect(err).NotTo(HaveOccurred())
		// CREATE INDEX plans the predicate too, so this very session now holds
		// the lock the function took: the same effect, seen on the setup side.
		_, err = watcher.Exec(ctx, "SELECT pg_advisory_unlock_all()")
		Expect(err).NotTo(HaveOccurred())
	})

	// holders counts the backends holding the lock, optionally only tusk's own.
	holders := func(onlyTusk bool) int {
		GinkgoHelper()
		q := `SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING (pid)
		      WHERE l.locktype = 'advisory' AND l.granted AND l.objid = $1
		        AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())`
		if onlyTusk {
			q += " AND a.application_name = 'tusk'"
		}
		var n int
		Expect(watcher.QueryRow(ctx, q, riskLockKey).Scan(&n)).To(Succeed())
		return n
	}
	req := func(sql string) client.ExplainRequest {
		return client.ExplainRequest{SQL: sql, Database: tmp.Name, Source: client.FromStatements, ConfirmedRisk: true}
	}

	It("evaluates a function reached only through a partial-index predicate, and it outlives the transaction", func() {
		Expect(holders(false)).To(BeZero())

		type out struct {
			res *client.ExplainResult
			err error
		}
		done := make(chan out, 1)
		go func() {
			r, err := database.Explain(ctx, req("SELECT * FROM orders WHERE id = 1"))
			done <- out{r, err}
		}()

		// The statement names no function. Planning ran one anyway, and its
		// session-level effect is visible to another session while planning.
		Eventually(func() int { return holders(true) }, 5*time.Second, 25*time.Millisecond).Should(Equal(1),
			"documented behavior: planning evaluated explain_ig(), which called a volatile function")

		var o out
		Eventually(done, 10*time.Second).Should(Receive(&o))
		Expect(o.err).NotTo(HaveOccurred())
		Expect(o.res.Plan).To(ContainSubstring("orders"))
	})

	It("does not return the connection to the pool: nothing of tusk's holds the lock afterwards", func() {
		_, err := database.Explain(ctx, req("SELECT * FROM orders WHERE id = 1"))
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() int { return holders(false) }, 5*time.Second, 50*time.Millisecond).Should(BeZero(),
			"the backend that planned was closed, so its session lock is gone")
		// And the pool still works: it opens a new connection.
		_, err = database.Explain(ctx, req("SELECT 1"))
		Expect(err).NotTo(HaveOccurred())
	})

	It("destroys the connection when planning fails too", func() {
		r := req("SELECT * FROM orders WHERE id = 1")
		r.StatementTimeout = 400 * time.Millisecond // inside the sleep, after the lock was taken
		_, err := database.Explain(ctx, r)
		Expect(client.IsPgError(err, "57014")).To(BeTrue(), "got %v", err)
		Eventually(func() int { return holders(false) }, 5*time.Second, 50*time.Millisecond).Should(BeZero())
	})

	It("does not plan at all, and runs nothing, for a privileged role that has not confirmed", func() {
		var super bool
		Expect(watcher.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super)).To(Succeed())
		if !super {
			Skip("the test role is not a superuser")
		}
		priv, err := database.ExplainPrivileged(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(priv).To(BeTrue())

		r := req("SELECT * FROM orders WHERE id = 1")
		r.ConfirmedRisk = false
		_, err = database.Explain(ctx, r)
		var ref *client.ExplainRefusal
		Expect(errors.As(err, &ref)).To(BeTrue(), "got %v", err)
		Expect(ref.Reason).To(Equal(client.RefuseNeedsConfirmation))
		Consistently(func() int { return holders(false) }, 1500*time.Millisecond, 100*time.Millisecond).Should(BeZero(),
			"the predicate function was not evaluated")
	})

	Describe("who counts as privileged", func() {
		role := func(name, create string) *client.DB {
			GinkgoHelper()
			_, err := watcher.Exec(ctx, "DROP ROLE IF EXISTS "+name)
			Expect(err).NotTo(HaveOccurred())
			_, err = watcher.Exec(ctx, create)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_, _ = watcher.Exec(context.Background(), "DROP OWNED BY "+name)
				_, _ = watcher.Exec(context.Background(), "DROP ROLE IF EXISTS "+name)
			})
			_, err = watcher.Exec(ctx, "GRANT SELECT ON orders TO "+name)
			Expect(err).NotTo(HaveOccurred())
			d, err := client.New(tmp.DSN + "&options=-c%20role%3D" + name)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(d.Close)
			return d
		}

		It("an ordinary role plans without confirming", func() {
			d := role("explain_risk_plain", "CREATE ROLE explain_risk_plain NOLOGIN")
			priv, err := d.ExplainPrivileged(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(priv).To(BeFalse())

			r := req("SELECT * FROM orders WHERE note = 'x'")
			r.ConfirmedRisk = false
			res, err := d.Explain(ctx, r)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.Privileged).To(BeFalse())
		})

		It("a member of pg_execute_server_program is privileged", func() {
			d := role("explain_risk_prog", "CREATE ROLE explain_risk_prog NOLOGIN IN ROLE pg_execute_server_program")
			priv, err := d.ExplainPrivileged(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(priv).To(BeTrue())
		})

		It("a member of pg_write_server_files is privileged, even without inheriting it", func() {
			d := role("explain_risk_files", "CREATE ROLE explain_risk_files NOLOGIN NOINHERIT IN ROLE pg_write_server_files")
			priv, err := d.ExplainPrivileged(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(priv).To(BeTrue())
		})

		It("a superuser is privileged", func() {
			var super bool
			Expect(watcher.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super)).To(Succeed())
			priv, err := database.ExplainPrivileged(ctx)
			Expect(err).NotTo(HaveOccurred())
			if super {
				Expect(priv).To(BeTrue())
			}
		})
	})

	It("refuses a statement hidden after a line comment ended by a lone CR, naming it as several statements, and creates nothing", func() {
		_, err := database.Explain(ctx, req("SELECT 1 --\r; COMMIT; CREATE TABLE pwn_b(a int --\n)"))
		var ref *client.ExplainRefusal
		Expect(errors.As(err, &ref)).To(BeTrue(), "want the refusal, not a server error: %v", err)
		Expect(ref.Reason).To(Equal(client.RefuseMultiple))
		var oid *uint32
		Expect(watcher.QueryRow(ctx, "SELECT to_regclass('pwn_b')::oid").Scan(&oid)).To(Succeed())
		Expect(oid).To(BeNil())
	})
})
