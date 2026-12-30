package client

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// Each EXPLAIN safety layer proven alone, by calling the unexported pieces
// with the layers above them removed. The public Explain specs show the whole
// stack refusing; these show that no layer is carried by another.
var _ = Describe("EXPLAIN layers in isolation", Label("integration"), Ordered, func() {
	var (
		ctx  context.Context
		tmp  *pgtest.TempDB
		conn *pgx.Conn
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
	})

	BeforeEach(func() {
		var err error
		conn, err = pgtest.Client(ctx, tmp.DSN, "explain-layers")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
	})

	exists := func(name string) bool {
		GinkgoHelper()
		var oid *uint32
		Expect(conn.QueryRow(ctx, "SELECT to_regclass($1)::oid", name).Scan(&oid)).To(Succeed())
		return oid != nil
	}

	Describe("layer 3: the extended protocol", func() {
		It("refuses a text of several commands at Parse, outside any transaction", func() {
			for _, sql := range []string{
				"EXPLAIN SELECT 1; SELECT 2",
				"EXPLAIN SELECT 1; CREATE TABLE explain_layer_pwned()",
			} {
				_, err := runPlan(ctx, conn, sql, false)
				Expect(IsPgError(err, "42601")).To(BeTrue(), "%s: %v", sql, err)
			}
			Expect(exists("explain_layer_pwned")).To(BeFalse())
		})

		It("refuses it for a generic plan too, before the simple protocol sees it", func() {
			_, err := runPlan(ctx, conn, "EXPLAIN SELECT $1; CREATE TABLE explain_layer_pwned()", true)
			Expect(err).To(HaveOccurred())
			Expect(IsPgError(err, "42601")).To(BeTrue(), "%v", err)
			Expect(exists("explain_layer_pwned")).To(BeFalse())
		})

		It("is the reason the simple protocol is not used: Conn.Exec would run both", func() {
			// The control. If this ever stops creating the table, the premise of
			// layer 3 changed and the comment in explain.go needs revisiting.
			_, err := conn.Exec(ctx, "SELECT 1; CREATE TABLE explain_layer_control()")
			Expect(err).NotTo(HaveOccurred())
			Expect(exists("explain_layer_control")).To(BeTrue())
			_, _ = conn.Exec(ctx, "DROP TABLE explain_layer_control")
		})
	})

	Describe("layer 4: the read-only transaction", func() {
		It("refuses a write that reached the server anyway", func() {
			Expect(beginPlanning(ctx, conn, time.Second, time.Second)).To(Succeed())
			defer rollback(conn)
			_, err := conn.Exec(ctx, "CREATE TABLE explain_layer_pwned()")
			Expect(IsPgError(err, "25006")).To(BeTrue(), "%v", err)
		})

		It("still plans EXPLAIN, which is what the transaction is for", func() {
			Expect(beginPlanning(ctx, conn, time.Second, time.Second)).To(Succeed())
			defer rollback(conn)
			lines, err := runPlan(ctx, conn, "EXPLAIN (FORMAT TEXT)\nSELECT 1", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(lines).NotTo(BeEmpty())
		})

		It("is over after rollback", func() {
			Expect(beginPlanning(ctx, conn, time.Second, time.Second)).To(Succeed())
			rollback(conn)
			Expect(conn.IsClosed()).To(BeFalse())
			Expect(conn.PgConn().TxStatus()).To(Equal(byte('I')))
			_, err := conn.Exec(ctx, "CREATE TABLE explain_layer_ok()")
			Expect(err).NotTo(HaveOccurred())
			_, _ = conn.Exec(ctx, "DROP TABLE explain_layer_ok")
		})
	})

	Describe("layer 5: the timeouts", func() {
		show := func(name string) string {
			GinkgoHelper()
			var v string
			Expect(conn.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&v)).To(Succeed())
			return v
		}

		It("applies inside the transaction and reverts with it", func() {
			beforeStmt, beforeLock := show("statement_timeout"), show("lock_timeout")
			Expect(beginPlanning(ctx, conn, 1500*time.Millisecond, 250*time.Millisecond)).To(Succeed())
			Expect(show("statement_timeout")).To(Equal("1500ms"))
			Expect(show("lock_timeout")).To(Equal("250ms"))
			rollback(conn)
			Expect(show("statement_timeout")).To(Equal(beforeStmt))
			Expect(show("lock_timeout")).To(Equal(beforeLock))
		})
	})

	Describe("explainOn ends the planning transaction itself", func() {
		// The public Explain destroys the connection, which would hide a
		// missing ROLLBACK: these specs run explainOn on a connection that
		// outlives it.
		run := func(sql string) (tainted bool, err error) {
			GinkgoHelper()
			_, tainted, err = explainOn(ctx, conn, ExplainRequest{SQL: sql, Database: tmp.Name, ConfirmedRisk: true})
			return tainted, err
		}
		clean := func() {
			GinkgoHelper()
			Expect(conn.IsClosed()).To(BeFalse())
			Expect(conn.PgConn().TxStatus()).To(Equal(byte('I')), "no transaction left open")
			var ro, lock string
			Expect(conn.QueryRow(ctx, "SELECT current_setting('transaction_read_only'), current_setting('lock_timeout')").Scan(&ro, &lock)).To(Succeed())
			Expect(ro).To(Equal("off"))
			Expect(lock).To(Equal("0"))
		}

		It("after a plan", func() {
			tainted, err := run("SELECT 1")
			Expect(err).NotTo(HaveOccurred())
			Expect(tainted).To(BeTrue(), "planning ran, so the connection must be destroyed by the caller")
			clean()
		})

		It("after a server error", func() {
			tainted, err := run("SELECT * FROM explain_layer_nope")
			Expect(IsPgError(err, "42P01")).To(BeTrue(), "%v", err)
			Expect(tainted).To(BeTrue())
			clean()
		})

		It("after a refusal, which never planned and so does not taint the connection", func() {
			tainted, err := run("SELECT 1; SELECT 2")
			Expect(err).To(HaveOccurred())
			Expect(tainted).To(BeFalse())
			clean()
		})
	})

	Describe("cleanup", func() {
		It("closes a connection whose transaction cannot be ended", func() {
			Expect(beginPlanning(ctx, conn, time.Second, time.Second)).To(Succeed())
			Expect(conn.PgConn().Conn().Close()).To(Succeed()) // the network drops
			rollback(conn)
			Expect(conn.IsClosed()).To(BeTrue())
		})
	})
})
