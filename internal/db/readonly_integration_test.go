package db_test

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// A read-only DB must not be able to cancel or terminate a real session by any
// exported method. Assertions never look at error text: it differs across
// PostgreSQL versions and these specs run on several.
var _ = Describe("read-only DB against PostgreSQL", Label("integration"), Ordered, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		readonly *db.DB
		normal   *db.DB
		admin    *pgx.Conn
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

		readonly, err = db.New(tmp.DSN, db.WithReadOnly())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(readonly.Close)
		normal, err = db.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(normal.Close)

		admin, err = pgtest.Client(ctx, tmp.DSN, pgtest.UniqueName("ro_admin"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = admin.Close(context.Background()) })
	})

	// victim is a session sleeping inside a query.
	type victim struct {
		conn *pgx.Conn
		pid  int
		id   db.BackendID
		done <-chan error
	}
	newVictim := func() victim {
		GinkgoHelper()
		conn, err := pgtest.Client(ctx, tmp.DSN, pgtest.UniqueName("ro_victim"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		v := victim{conn: conn, pid: int(conn.PgConn().PID())}
		v.done = pgtest.Background(ctx, conn, "SELECT pg_sleep(60)")
		Eventually(func() (bool, error) { return sleeping(ctx, admin, v.pid) }).WithTimeout(5 * time.Second).Should(BeTrue())
		Expect(admin.QueryRow(ctx, "SELECT backend_start FROM pg_stat_activity WHERE pid = $1", v.pid).Scan(&v.id.BackendStart)).To(Succeed())
		v.id.PID = v.pid
		return v
	}

	It("cannot cancel a victim by any method, and the victim is untouched", func() {
		v := newVictim()
		target := db.BackendTarget(v.id)
		queryTarget := db.QueryTarget(v.id, time.Now())

		for name, err := range map[string]error{
			"CancelQuery":          readonly.CancelQuery(ctx, v.pid),
			"CancelQueryByID":      readonly.CancelQueryByID(ctx, target),
			"CancelQueryByID/qry":  readonly.CancelQueryByID(ctx, queryTarget),
			"TerminateBackend":     readonly.TerminateBackend(ctx, v.pid),
			"TerminateBackendByID": readonly.TerminateBackendByID(ctx, target),
		} {
			Expect(errors.Is(err, db.ErrReadOnly)).To(BeTrue(), name)
		}

		Consistently(v.done).WithTimeout(2 * time.Second).ShouldNot(Receive())
		alive, err := sleeping(ctx, admin, v.pid)
		Expect(err).NotTo(HaveOccurred())
		Expect(alive).To(BeTrue(), "victim must still be running its query")

		// The same victim is signalable by a DB that is not read-only, so the
		// refusals above are down to the option and not to the setup.
		Expect(normal.CancelQuery(ctx, v.pid)).To(Succeed())
		Eventually(v.done).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
	})

	It("still lets a DB that is not read-only terminate by ID", func() {
		v := newVictim()
		Expect(normal.TerminateBackendByID(ctx, db.BackendTarget(v.id))).To(Succeed())
		Eventually(v.done).WithTimeout(5 * time.Second).Should(Receive(HaveOccurred()))
		Eventually(func() (int, error) {
			var n int
			err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", v.pid).Scan(&n)
			return n, err
		}).WithTimeout(5 * time.Second).Should(BeZero())
	})

	It("keeps reading while refusing to signal", func() {
		_, err := readonly.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
	})
})

// sleeping reports whether pid is running its pg_sleep query.
func sleeping(ctx context.Context, conn *pgx.Conn, pid int) (bool, error) {
	var n int
	err := conn.QueryRow(ctx,
		"SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND state = 'active' AND query LIKE '%pg_sleep%'", pid).Scan(&n)
	return n == 1, err
}
