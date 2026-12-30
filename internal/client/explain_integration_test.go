package client_test

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// EXPLAIN specs against a real server. They try to make the planner run
// something it must not, and check the database afterwards.
var _ = Describe("Explain against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
		version  int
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

		Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)).To(Succeed())

		_, err = database.Pool().Exec(ctx, `
			CREATE TABLE explain_t (id int PRIMARY KEY, v text);
			INSERT INTO explain_t SELECT g, 'row' || g FROM generate_series(1, 20) g;
			CREATE SEQUENCE explain_seq;
			CREATE FUNCTION explain_slow() RETURNS int LANGUAGE plpgsql IMMUTABLE AS 'BEGIN PERFORM pg_sleep(3); RETURN 1; END'`)
		Expect(err).NotTo(HaveOccurred())
	})

	req := func(sql string) client.ExplainRequest {
		// The test role is usually a superuser, which must confirm.
		return client.ExplainRequest{SQL: sql, Database: tmp.Name, Source: client.FromStatements, ConfirmedRisk: true}
	}
	count := func(table string) int {
		GinkgoHelper()
		var n int
		Expect(database.Pool().QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n)).To(Succeed())
		return n
	}
	exists := func(name string) bool {
		GinkgoHelper()
		var oid *uint32
		Expect(database.Pool().QueryRow(ctx, "SELECT to_regclass($1)::oid", name).Scan(&oid)).To(Succeed())
		return oid != nil
	}
	refused := func(err error, reason client.ExplainReason) {
		GinkgoHelper()
		var ref *client.ExplainRefusal
		Expect(errors.As(err, &ref)).To(BeTrue(), "want a refusal, got %v", err)
		Expect(ref.Reason).To(Equal(reason))
	}

	It("explains a normal SELECT", func() {
		res, err := database.Explain(ctx, req("SELECT * FROM explain_t WHERE id = 3"))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Plan).To(ContainSubstring("explain_t"))
		Expect(res.Statement).To(Equal("SELECT * FROM explain_t WHERE id = 3"))
		Expect(res.Generic).To(BeFalse())
		Expect(res.Database).To(Equal(tmp.Name))
		Expect(res.Role).NotTo(BeEmpty())
		Expect(res.SearchPath).NotTo(BeEmpty())
		Expect(res.ServerVersion).To(Equal(version))
	})

	It("never executes the statement: no ANALYZE, so no actual times", func() {
		res, err := database.Explain(ctx, req("SELECT * FROM explain_t"))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Plan).NotTo(ContainSubstring("actual time"))
		Expect(res.Plan).NotTo(ContainSubstring("Execution Time"))
	})

	Describe("placeholders", func() {
		It("uses a generic plan on 16 and newer, and refuses cleanly on older servers", func() {
			res, err := database.Explain(ctx, req("SELECT * FROM explain_t WHERE id = $1"))
			if version >= 160000 {
				Expect(err).NotTo(HaveOccurred())
				Expect(res.Generic).To(BeTrue())
				Expect(res.Plan).To(ContainSubstring("explain_t"))
				return
			}
			refused(err, client.RefuseNeedsGeneric)
			Expect(err.Error()).To(ContainSubstring("Postgres 16"))
		})

		It("leaves the connection usable afterwards", func() {
			for range 3 {
				_, _ = database.Explain(ctx, req("SELECT * FROM explain_t WHERE id = $1"))
			}
			Expect(count("explain_t")).To(Equal(20))
		})
	})

	Describe("a second statement", func() {
		It("is refused before anything is sent, and nothing is created", func() {
			_, err := database.Explain(ctx, req("SELECT 1; CREATE TABLE explain_pwned()"))
			refused(err, client.RefuseMultiple)
			Expect(exists("explain_pwned")).To(BeFalse())
		})

		It("is refused when hidden behind lexical tricks", func() {
			for _, sql := range []string{
				"SELECT 'x'; CREATE TABLE explain_pwned()",
				"SELECT 1 /* ; */; CREATE TABLE explain_pwned()",
				"SELECT $$a$$;CREATE TABLE explain_pwned()",
			} {
				_, err := database.Explain(ctx, req(sql))
				refused(err, client.RefuseMultiple)
			}
			Expect(exists("explain_pwned")).To(BeFalse())
		})
	})

	Describe("data-modifying statements", func() {
		It("are explained and change nothing", func() {
			for _, sql := range []string{
				"DELETE FROM explain_t",
				"UPDATE explain_t SET v = 'changed'",
				"INSERT INTO explain_t SELECT g + 100, 'x' FROM generate_series(1, 5) g",
				"WITH d AS (DELETE FROM explain_t RETURNING *) SELECT * FROM d",
			} {
				res, err := database.Explain(ctx, req(sql))
				Expect(err).NotTo(HaveOccurred(), sql)
				Expect(res.Plan).NotTo(BeEmpty(), sql)
			}
			Expect(count("explain_t")).To(Equal(20))
			var changed int
			Expect(database.Pool().QueryRow(ctx, "SELECT count(*) FROM explain_t WHERE v = 'changed'").Scan(&changed)).To(Succeed())
			Expect(changed).To(BeZero())
		})
	})

	Describe("functions", func() {
		It("is not executed by planning a volatile call", func() {
			start := time.Now()
			_, err := database.Explain(ctx, req("SELECT pg_sleep(5)"))
			Expect(err).NotTo(HaveOccurred())
			Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
		})

		It("does not advance a sequence", func() {
			_, err := database.Explain(ctx, req("SELECT nextval('explain_seq')"))
			Expect(err).NotTo(HaveOccurred())
			var called bool
			Expect(database.Pool().QueryRow(ctx, "SELECT is_called FROM explain_seq").Scan(&called)).To(Succeed())
			Expect(called).To(BeFalse())
		})
	})

	Describe("timeouts", func() {
		It("fails with a lock timeout, quickly, when another session holds a conflicting lock", func() {
			holder, err := pgtest.Client(ctx, tmp.DSN, "explain-lock-holder")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = holder.Close(context.Background()) })
			_, err = holder.Exec(ctx, "BEGIN; LOCK TABLE explain_t IN ACCESS EXCLUSIVE MODE")
			Expect(err).NotTo(HaveOccurred())
			defer func() { _, _ = holder.Exec(ctx, "ROLLBACK") }()

			r := req("SELECT * FROM explain_t")
			r.LockTimeout = 300 * time.Millisecond
			start := time.Now()
			_, err = database.Explain(ctx, r)
			Expect(err).To(HaveOccurred())
			Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second), "must not hang")
			Expect(client.IsPgError(err, "55P03")).To(BeTrue(), "got %v", err)
			Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindTimeout))
		})

		It("fails with a statement timeout when planning is slow", func() {
			r := req("SELECT explain_slow()") // immutable: evaluated while planning
			r.StatementTimeout = 300 * time.Millisecond
			start := time.Now()
			_, err := database.Explain(ctx, r)
			Expect(err).To(HaveOccurred())
			Expect(time.Since(start)).To(BeNumerically("<", 2500*time.Millisecond))
			Expect(client.IsPgError(err, "57014")).To(BeTrue(), "got %v", err)
			Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindTimeout))
		})

		It("leaves no timeout, transaction or read-only setting on the pooled connection", func() {
			r := req("SELECT * FROM explain_t")
			r.StatementTimeout = 777 * time.Millisecond
			r.LockTimeout = 333 * time.Millisecond
			_, err := database.Explain(ctx, r)
			Expect(err).NotTo(HaveOccurred())

			for range 6 { // cycle through the whole pool
				var stmt, lock, ro, state string
				Expect(database.Pool().QueryRow(ctx, `
					SELECT current_setting('statement_timeout'), current_setting('lock_timeout'),
					       current_setting('transaction_read_only'),
					       CASE WHEN now() = statement_timestamp() THEN 'fresh' ELSE 'in txn' END`).
					Scan(&stmt, &lock, &ro, &state)).To(Succeed())
				Expect(stmt).To(Equal("5s"))
				Expect(lock).To(Equal("0"))
				Expect(ro).To(Equal("off"))
			}
		})
	})

	Describe("errors", func() {
		It("classifies a syntax error by SQLSTATE", func() {
			_, err := database.Explain(ctx, req("SELECT FROM WHERE"))
			Expect(client.IsPgError(err, "42601")).To(BeTrue(), "got %v", err)
			Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindSyntax))
		})

		It("classifies a missing table", func() {
			_, err := database.Explain(ctx, req("SELECT * FROM explain_nope"))
			Expect(client.IsPgError(err, "42P01")).To(BeTrue(), "got %v", err)
			Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindMissing))
		})

		It("classifies a missing privilege", func() {
			_, err := database.Pool().Exec(ctx, `
				DO $$ BEGIN
					IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'explain_noaccess') THEN
						CREATE ROLE explain_noaccess NOLOGIN;
					END IF;
				END $$;
				GRANT USAGE ON SCHEMA public TO explain_noaccess;
				GRANT explain_noaccess TO CURRENT_USER`)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_, _ = database.Pool().Exec(context.Background(), "REVOKE ALL ON SCHEMA public FROM explain_noaccess")
				_, _ = database.Pool().Exec(context.Background(), "DROP ROLE IF EXISTS explain_noaccess")
			})
			restricted, err := client.New(tmp.DSN + "&options=-c%20role%3Dexplain_noaccess")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(restricted.Close)

			_, err = restricted.Explain(ctx, req("SELECT * FROM explain_t"))
			Expect(client.IsPgError(err, "42501")).To(BeTrue(), "got %v", err)
			Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindPermission))
		})
	})

	Describe("refusals made before the server is asked to plan", func() {
		It("refuses another database", func() {
			r := req("SELECT 1")
			r.Database = "some_other_db"
			_, err := database.Explain(ctx, r)
			refused(err, client.RefuseOtherDatabase)
		})

		It("refuses text cut off by track_activity_query_size, as pg_stat_activity really shows it", func() {
			conn, err := pgtest.Client(ctx, tmp.DSN, "explain-long")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = conn.Close(context.Background()) })
			long := "SELECT pg_sleep(20), 1" + strings.Repeat(" ", 2000) + ", 2"
			done := pgtest.Background(ctx, conn, long)
			DeferCleanup(func() {
				_, _ = database.Pool().Exec(context.Background(),
					"SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE application_name = 'explain-long'")
				Eventually(done, 5*time.Second).Should(Receive())
			})

			var text string
			Eventually(func() (string, error) {
				err := database.Pool().QueryRow(ctx,
					"SELECT query FROM pg_stat_activity WHERE application_name = 'explain-long' AND state = 'active'").Scan(&text)
				if errors.Is(err, pgx.ErrNoRows) {
					return "", nil
				}
				return text, err
			}, 5*time.Second, 50*time.Millisecond).ShouldNot(BeEmpty())
			Expect(len(text)).To(BeNumerically("<", len(long)), "the server cut it")

			_, err = database.Explain(ctx, client.ExplainRequest{SQL: text, Database: tmp.Name, Source: client.FromActivity})
			refused(err, client.RefuseTruncated)
		})
	})
})
