package client_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// Maintenance specs. The server in CI is fresh: no replicas, no bloat, no
// running vacuum, so each spec makes what it needs and removes it.
var _ = Describe("GetMaintenance against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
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
	})

	dial := func(app string) (*pgx.Conn, int) {
		GinkgoHelper()
		conn, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		return conn, int(conn.PgConn().PID())
	}
	exec := func(conn *pgx.Conn, sql string, args ...any) {
		GinkgoHelper()
		_, err := conn.Exec(ctx, sql, args...)
		Expect(err).NotTo(HaveOccurred())
	}
	status := func(d *client.DB) *client.MaintenanceStatus {
		GinkgoHelper()
		st, err := d.GetMaintenance(ctx)
		Expect(err).NotTo(HaveOccurred())
		return st
	}
	holderBy := func(st *client.MaintenanceStatus, kind client.HolderKind, id string) (client.XminHolder, int) {
		for i, h := range st.Holders {
			if h.Kind == kind && h.ID == id {
				return h, i
			}
		}
		return client.XminHolder{}, -1
	}

	It("reports the connected database, the freeze limit and whether other roles' sessions are visible", func() {
		var freeze int64
		var sees bool
		Expect(database.Pool().QueryRow(ctx,
			"SELECT current_setting('autovacuum_freeze_max_age')::bigint, pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')",
		).Scan(&freeze, &sees)).To(Succeed())

		st := status(database)
		Expect(st.Database).To(Equal(tmp.Name))
		Expect(st.FreezeMaxAge).To(Equal(freeze))
		Expect(st.SeesAll).To(Equal(sees))
	})

	Describe("database XID ages", func() {
		It("lists every database with its age, oldest first", func() {
			st := status(database)
			names := make([]string, 0, len(st.Databases))
			for _, d := range st.Databases {
				names = append(names, d.Name)
				Expect(d.XIDAge).To(BeNumerically(">=", 0))
				Expect(d.XIDAge).To(BeNumerically("<=", client.WraparoundXIDs))
			}
			Expect(names).To(ContainElements(tmp.Name, "template0"))
			Expect(slices.IsSortedFunc(st.Databases, func(a, b client.DatabaseAge) int {
				return int(b.XIDAge - a.XIDAge)
			})).To(BeTrue())
		})
	})

	Describe("tables", func() {
		It("reads dead tuples, vacuum times, XID age and a per-table freeze limit", func() {
			setup, _ := dial("tusk_test_maint")
			exec(setup, `
				CREATE SCHEMA "Maint";
				CREATE TABLE "Maint"."Bloat Me" (id int PRIMARY KEY, pad text);
				ALTER TABLE "Maint"."Bloat Me" SET (autovacuum_enabled = false, autovacuum_freeze_max_age = 150000000);
				INSERT INTO "Maint"."Bloat Me" SELECT g, repeat('x', 50) FROM generate_series(1, 2000) g;
				DELETE FROM "Maint"."Bloat Me" WHERE id % 2 = 0;
			`)
			// Statistics are flushed when the session ends.
			Expect(setup.Close(ctx)).To(Succeed())

			find := func() (client.TableMaintenance, bool) {
				for _, t := range status(database).Tables {
					if t.Schema == "Maint" && t.Name == "Bloat Me" {
						return t, true
					}
				}
				return client.TableMaintenance{}, false
			}
			Eventually(func() int64 { t, _ := find(); return t.Dead }).WithTimeout(10 * time.Second).WithPolling(200 * time.Millisecond).
				Should(BeNumerically(">=", 1000))

			t, _ := find()
			Expect(t.Live).To(BeNumerically(">", 0))
			Expect(t.DeadRatio()).To(And(BeNumerically(">", 0), BeNumerically("<", 1)))
			Expect(t.XIDAge).To(BeNumerically(">=", 0))
			Expect(t.FreezeMaxAge).To(Equal(int64(150000000)), "the table's own autovacuum_freeze_max_age wins")
			Expect(t.FreezePercent()).To(BeNumerically("<", 1))
			Expect(t.LastVacuumed()).To(BeNil())
			Expect(t.LastAnalyzed()).To(BeNil())

			c, _ := dial("tusk_test_maint")
			exec(c, `VACUUM (ANALYZE) "Maint"."Bloat Me"`)
			Expect(c.Close(ctx)).To(Succeed())
			Eventually(func() *time.Time { t, _ := find(); return t.LastVacuumed() }).WithTimeout(10 * time.Second).WithPolling(200 * time.Millisecond).
				ShouldNot(BeNil())
			Eventually(func() *time.Time { t, _ := find(); return t.LastAnalyzed() }).WithTimeout(10 * time.Second).WithPolling(200 * time.Millisecond).
				ShouldNot(BeNil())
		})

		It("uses the server's freeze limit for a table without its own", func() {
			setup, _ := dial("tusk_test_maint")
			exec(setup, `CREATE TABLE plain_table (id int)`)
			st := status(database)
			for _, t := range st.Tables {
				if t.Name == "plain_table" {
					Expect(t.FreezeMaxAge).To(Equal(st.FreezeMaxAge))
					return
				}
			}
			Fail("plain_table not listed")
		})

		It("orders by XID age, then by dead tuples", func() {
			tables := status(database).Tables
			Expect(tables).NotTo(BeEmpty())
			for i := 1; i < len(tables); i++ {
				a, b := tables[i-1], tables[i]
				Expect(a.XIDAge >= b.XIDAge).To(BeTrue(), "%s.%s then %s.%s", a.Schema, a.Name, b.Schema, b.Name)
				if a.XIDAge == b.XIDAge {
					Expect(a.Dead >= b.Dead).To(BeTrue(), "%s.%s then %s.%s", a.Schema, a.Name, b.Schema, b.Name)
				}
			}
		})
	})

	Describe("running maintenance", func() {
		It("reports a running vacuum with its table, phase and progress", func() {
			c, pid := dial("tusk_test_vacuum")
			exec(c, `
				CREATE TABLE vac_big (id int, pad text);
				INSERT INTO vac_big SELECT g, repeat('x', 100) FROM generate_series(1, 20000) g;
				UPDATE vac_big SET pad = pad || 'y';
				SET vacuum_cost_delay = '20ms';
				SET vacuum_cost_limit = 1;
			`)
			done := pgtest.Background(ctx, c, "VACUUM vac_big")
			// Registered right after the goroutine starts so it runs before the
			// connection is closed, even when an assertion below fails.
			DeferCleanup(func() {
				_, _ = database.Pool().Exec(context.Background(), "SELECT pg_cancel_backend($1)", pid)
				<-done
			})

			// The first sample can be the initializing phase, where the heap size
			// is not known yet (total 0): wait for a row that has a block count
			// rather than depending on catching a particular phase.
			var job client.MaintenanceJob
			Eventually(func() bool {
				for _, j := range status(database).Jobs {
					if j.PID == pid {
						job = j
						_, ok := j.Percent()
						return ok
					}
				}
				return false
			}).WithTimeout(15*time.Second).WithPolling(100*time.Millisecond).Should(BeTrue(), "the vacuum shows up in progress with a block count")

			pct, ok := job.Percent()
			Expect(job).To(And(
				HaveField("Kind", "vacuum"),
				HaveField("Database", tmp.Name),
				HaveField("Table", "vac_big"),
				HaveField("Phase", Not(BeEmpty())),
				HaveField("User", Not(BeEmpty())),
				HaveField("Autovacuum", BeFalse()),
				HaveField("Wraparound", BeFalse()),
				HaveField("Hidden", BeFalse()),
				HaveField("BlocksTotal", Not(BeNil())),
				HaveField("Duration", Not(BeNil())),
			))
			Expect(ok).To(BeTrue())
			Expect(pct).To(And(BeNumerically(">=", 0), BeNumerically("<=", 100)))

			// Let a role that may not see other sessions look at it.
			setup, _ := dial("tusk_test_vacuum")
			role := pgtest.UniqueName("tusk_maintro")
			exec(setup, "CREATE ROLE "+role+" NOLOGIN")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })
			limited, err := client.New(tmp.DSN + "&options=-c%20role%3D" + role)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(limited.Close)

			st := status(limited)
			Expect(st.SeesAll).To(BeFalse())
			var hidden *client.MaintenanceJob
			for i, j := range st.Jobs {
				if j.PID == pid {
					hidden = &st.Jobs[i]
				}
			}
			if hidden != nil { // the vacuum may have been canceled already on a slow server
				Expect(hidden.Hidden).To(BeTrue())
				Expect(hidden.Phase).To(BeEmpty())
				Expect(hidden.BlocksTotal).To(BeNil(), "hidden counters are unknown, not zero")
			}

			// Stop the vacuum; it was only slow so it could be observed.
			exec(setup, "SELECT pg_cancel_backend($1)", pid)
			var vacErr error
			Eventually(done).WithTimeout(10 * time.Second).Should(Receive(&vacErr))
			var pgErr *pgconn.PgError
			Expect(errors.As(vacErr, &pgErr)).To(BeTrue(), "the vacuum was canceled: %v", vacErr)
			Expect(pgErr.Code).To(Equal("57014")) // query_canceled
		})
	})

	Describe("xmin holders", func() {
		It("lists open transactions, the oldest horizon first", func() {
			older, olderPID := dial("tusk_test_xmin_old")
			exec(older, "BEGIN")
			var x int64
			Expect(older.QueryRow(ctx, "SELECT txid_current()").Scan(&x)).To(Succeed())

			// Burn transaction IDs so the second transaction is younger.
			burner, _ := dial("tusk_test_xmin_burn")
			for range 5 {
				Expect(burner.QueryRow(ctx, "SELECT txid_current()").Scan(&x)).To(Succeed())
			}

			newer, newerPID := dial("tusk_test_xmin_new")
			exec(newer, "BEGIN")
			Expect(newer.QueryRow(ctx, "SELECT txid_current()").Scan(&x)).To(Succeed())

			st := status(database)
			o, oi := holderBy(st, client.HolderSession, strconv.Itoa(olderPID))
			n, ni := holderBy(st, client.HolderSession, strconv.Itoa(newerPID))
			Expect(oi).To(BeNumerically(">=", 0), "older transaction listed")
			Expect(ni).To(BeNumerically(">=", 0), "newer transaction listed")
			// Any snapshot taken while the older transaction runs has an xmin no
			// newer than its XID, so the younger session is held back as far.
			Expect(o.Age).To(BeNumerically(">=", n.Age))
			Expect(o.Age).To(BeNumerically(">=", 6), "the burned transaction IDs are behind its XID")
			Expect(o).To(And(
				HaveField("PID", olderPID),
				HaveField("Detail", ContainSubstring("tusk_test_xmin_old")),
				HaveField("Detail", ContainSubstring(tmp.Name)),
				HaveField("Since", Not(BeNil())),
				HaveField("Query", Not(BeEmpty())),
			))
			Expect(slices.IsSortedFunc(st.Holders, func(a, b client.XminHolder) int { return int(b.Age - a.Age) })).To(BeTrue())
			Expect(len(st.Holders)).To(BeNumerically("<=", 10))
		})

		It("does not list a session without a transaction or snapshot", func() {
			_, idlePID := dial("tusk_test_xmin_idle")
			st := status(database)
			_, i := holderBy(st, client.HolderSession, strconv.Itoa(idlePID))
			Expect(i).To(Equal(-1))
		})

		It("lists a prepared transaction by its gid", func() {
			c, _ := dial("tusk_test_prepared")
			gid := pgtest.UniqueName("tusk_gid")
			exec(c, "CREATE TABLE IF NOT EXISTS prep_scratch (v int)")
			exec(c, "BEGIN")
			exec(c, "INSERT INTO prep_scratch VALUES (1)")
			if _, err := c.Exec(ctx, "PREPARE TRANSACTION '"+gid+"'"); err != nil {
				_, _ = c.Exec(ctx, "ROLLBACK")
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && slices.Contains([]string{"55000", "0A000"}, pgErr.Code) {
					Skip("prepared transactions are not enabled (max_prepared_transactions) or not allowed here")
				}
				Expect(err).NotTo(HaveOccurred())
			}
			DeferCleanup(func() {
				admin, err := pgtest.Client(context.Background(), tmp.DSN, "tusk_test_prepared")
				if err == nil {
					_, _ = admin.Exec(context.Background(), "ROLLBACK PREPARED '"+gid+"'")
					_ = admin.Close(context.Background())
				}
			})

			h, i := holderBy(status(database), client.HolderPrepared, gid)
			Expect(i).To(BeNumerically(">=", 0))
			Expect(h.Detail).To(Equal(tmp.Name))
			Expect(h.Since).NotTo(BeNil())
			Expect(h.Age).To(BeNumerically(">=", 0))
		})

		It("lists a slot's xmin only when the slot holds one", func() {
			name := pgtest.UniqueName("tusk_xslot")
			c, _ := dial("tusk_test_xslot")
			if _, err := c.Exec(ctx, "SELECT pg_create_physical_replication_slot($1, true)", name); err != nil {
				Skip("cannot create a replication slot here")
			}
			DeferCleanup(func() { _, _ = c.Exec(context.Background(), "SELECT pg_drop_replication_slot($1)", name) })

			slots, err := database.GetReplicationSlots(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, s := range slots {
				if s.Name == name {
					Expect(s.XminAge).To(BeNil(), "a physical slot without hot_standby_feedback holds no xmin")
					Expect(s.CatalogXminAge).To(BeNil())
				}
			}
			_, i := holderBy(status(database), client.HolderSlot, name)
			Expect(i).To(Equal(-1))
		})
	})

	It("reads a standby, where age() and the progress views must still work", func() {
		dsn := os.Getenv(envStandbyDSN)
		if dsn == "" {
			Skip(envStandbyDSN + " not set (needs a hot standby)")
		}
		sb, err := client.New(dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(sb.Close)

		st := status(sb)
		Expect(st.Databases).NotTo(BeEmpty())
		Expect(st.FreezeMaxAge).To(BeNumerically(">", 0))
	})
})
