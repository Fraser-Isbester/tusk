package client_test

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// These specs create throwaway roles (the admin DSN must be allowed to
// CREATE ROLE, as in the other integration specs) and connect as each.
var _ = Describe("Capabilities against PostgreSQL", Label("integration"), Ordered, func() {
	var (
		ctx   context.Context
		tmp   *pgtest.TempDB
		admin *pgx.Conn
	)
	const password = "tusk-test-pw" //nolint:gosec // throwaway test role password
	var connectWith func(attrs string, grants ...string) (string, *client.DB)

	// connectAs creates a LOGIN role, applies grants, and returns a pool
	// connected as that role.
	connectAs := func(grants ...string) (string, *client.DB) { return connectWith("", grants...) }
	connectWith = func(attrs string, grants ...string) (string, *client.DB) {
		GinkgoHelper()
		role := pgtest.UniqueName("tusk_cap")
		_, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN "+attrs+" PASSWORD '"+password+"'")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, _ = admin.Exec(context.Background(), "DROP OWNED BY "+role)
			_, err := admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
			Expect(err).NotTo(HaveOccurred())
		})
		for _, g := range grants {
			_, err := admin.Exec(ctx, g+" TO "+role)
			Expect(err).NotTo(HaveOccurred())
		}
		u, err := url.Parse(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		u.User = url.UserPassword(role, password)
		d, err := client.New(u.String())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		return role, d
	}

	// plainVictim opens a session owned by an ordinary role: pg_signal_backend
	// can never signal superuser sessions, so a superuser victim would make
	// the "granted" case fail for reasons unrelated to the grant.
	// backendID identifies c's backend, as the signal methods require.
	backendID := func(c *pgx.Conn) client.BackendID {
		GinkgoHelper()
		pid := int(c.PgConn().PID())
		var start time.Time
		Expect(c.QueryRow(ctx, "SELECT backend_start FROM pg_stat_activity WHERE pid = $1", pid).Scan(&start)).To(Succeed())
		return client.BackendID{PID: pid, BackendStart: start}
	}

	plainVictim := func() *pgx.Conn {
		GinkgoHelper()
		role, _ := connectAs()
		u, err := url.Parse(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		u.User = url.UserPassword(role, password)
		c, err := pgtest.Client(ctx, u.String(), pgtest.UniqueName("cap_victim"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = c.Close(context.Background()) })
		return c
	}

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
		admin, err = pgx.Connect(ctx, tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = admin.Close(context.Background()) })
	})

	It("reports no privileges for a role without grants", func() {
		role, d := connectAs()
		caps, err := d.Capabilities(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(caps.User).To(Equal(role))
		Expect(caps.Superuser).To(BeFalse())
		Expect(caps.ReadAllStats).To(BeFalse())
		Expect(caps.SignalBackend).To(BeFalse())
		Expect(caps.ServerVersionNum).To(BeNumerically(">=", 140000))
		Expect(caps.InRecovery).To(BeFalse())
		Expect(caps.StatStatements).NotTo(Equal(client.StatStatementsOK)) // empty database: extension not created
		Expect(caps.Problems()).To(HaveLen(3))
		Expect(caps.Problems()[0].Fix).To(Equal("GRANT pg_read_all_stats TO " + client.QuoteIdent(role) + ";"))
	})

	It("reports stats but not signaling for pg_monitor only", func() {
		_, d := connectAs("GRANT pg_monitor")
		caps, err := d.Capabilities(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(caps.ReadAllStats).To(BeTrue())
		Expect(caps.SignalBackend).To(BeFalse())
		Expect(caps.Problems()).To(ContainElement(HaveField("Fix", ContainSubstring("pg_signal_backend"))))
	})

	It("reports both for pg_monitor plus pg_signal_backend", func() {
		_, d := connectAs("GRANT pg_monitor", "GRANT pg_signal_backend")
		caps, err := d.Capabilities(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(caps.ReadAllStats).To(BeTrue())
		Expect(caps.SignalBackend).To(BeTrue())
		Expect(caps.Problems()).NotTo(ContainElement(HaveField("Feature", ContainSubstring("pg_signal_backend"))))
	})

	It("does not count privileges a NOINHERIT role has not activated", func() {
		// NOINHERIT must be set before the GRANT: PostgreSQL 16+ records the
		// inherit option on the grant itself.
		_, d := connectWith("NOINHERIT", "GRANT pg_monitor")
		caps, err := d.Capabilities(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(caps.ReadAllStats).To(BeFalse())
	})

	It("reports a superuser as fully privileged", func() {
		var super bool
		Expect(admin.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super)).To(Succeed())
		if !super {
			Skip("admin DSN role is not a superuser")
		}
		d, err := client.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		caps, err := d.Capabilities(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(caps.Superuser).To(BeTrue())
		Expect(caps.ReadAllStats).To(BeTrue())
		Expect(caps.SignalBackend).To(BeTrue())
	})

	It("returns an actionable SQLSTATE 42501-derived error when signaling without pg_signal_backend", func() {
		_, d := connectAs("GRANT pg_monitor")

		victim := plainVictim()
		target := client.BackendTarget(backendID(victim))

		for name, fn := range map[string]func(context.Context, client.Target) error{
			"cancel":    d.CancelQueryByID,
			"terminate": d.TerminateBackendByID,
		} {
			err := fn(ctx, target)
			Expect(err).To(HaveOccurred(), name)
			Expect(errors.Is(err, client.ErrInsufficientPrivilege)).To(BeTrue(), name)
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue(), name)
			Expect(pgErr.Code).To(Equal("42501"), name)
		}
		// The victim was never signaled.
		Consistently(func() error { _, err := victim.Exec(ctx, "SELECT 1"); return err }).
			WithTimeout(500 * time.Millisecond).Should(Succeed())
	})

	It("can signal other users' sessions once pg_signal_backend is granted", func() {
		_, d := connectAs("GRANT pg_monitor", "GRANT pg_signal_backend")
		victim := plainVictim()
		Expect(d.TerminateBackendByID(ctx, client.BackendTarget(backendID(victim)))).To(Succeed())
	})
})
