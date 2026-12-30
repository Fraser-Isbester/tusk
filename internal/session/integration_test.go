package session_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/session"
)

// Switching database opens a second session on the same server, with the same
// credentials, and each one reads through its own pool.
var _ = Describe("Opener.Open against PostgreSQL", Label("integration"), Ordered, func() {
	var (
		ctx  = context.Background()
		a, b *pgtest.TempDB
		prof config.Profile
	)

	BeforeAll(func() {
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		var err error
		a, err = pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(a.Drop(context.Background())).To(Succeed()) })
		b, err = pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(b.Drop(context.Background())).To(Succeed()) })
		prof = config.Profile{URL: a.DSN}
	})

	open := func(database string) *session.Session {
		GinkgoHelper()
		s, err := session.Opener{Refresh: config.MinRefreshInterval}.Open(ctx, session.Spec{Name: "it", Profile: prof, Database: database})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(s.Close)
		return s
	}

	currentDatabase := func(s *session.Session) string {
		GinkgoHelper()
		var name string
		Expect(s.Source.(*client.DB).Pool().QueryRow(ctx, "SELECT current_database()").Scan(&name)).To(Succeed())
		return name
	}

	It("connects to the profile's own database by default", func() {
		s := open("")
		Expect(s.Database).To(Equal(a.Name))
		Expect(currentDatabase(s)).To(Equal(a.Name))
		Expect(s.ConnUser).NotTo(BeEmpty())
	})

	It("lists connectable databases, without templates", func() {
		s := open("")
		names, err := s.Source.ListDatabases(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(ContainElements(a.Name, b.Name))
		Expect(names).NotTo(ContainElements("template0", "template1"))
	})

	It("switches to the other database with the same credentials and sees its sessions", func() {
		appA, appB := pgtest.UniqueName("sw_a"), pgtest.UniqueName("sw_b")
		ca, err := pgtest.Client(ctx, a.DSN, appA)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = ca.Close(context.Background()) })
		cb, err := pgtest.Client(ctx, b.DSN, appB)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = cb.Close(context.Background()) })
		// A session that is mid-statement shows up as an active query.
		doneA := pgtest.Background(ctx, ca, "SELECT pg_sleep(30)")
		doneB := pgtest.Background(ctx, cb, "SELECT pg_sleep(30)")

		sa := open(a.Name)
		sb := open(b.Name)
		// Registered after the connections' cleanups, so it runs before them:
		// end the sleeps and wait, as a pgx connection is not safe to close
		// mid-statement.
		DeferCleanup(func() {
			for _, c := range []*pgx.Conn{ca, cb} {
				_, _ = sb.Source.(*client.DB).Pool().Exec(ctx, "SELECT pg_cancel_backend($1)", c.PgConn().PID())
			}
			Eventually(doneA).Should(Receive())
			Eventually(doneB).Should(Receive())
		})
		Expect(currentDatabase(sa)).To(Equal(a.Name))
		Expect(currentDatabase(sb)).To(Equal(b.Name))
		Expect(sb.ConnUser).To(Equal(sa.ConnUser), "the same credentials")

		sees := func(s *session.Session, app, database string) func() bool {
			return func() bool {
				qs, err := s.Source.GetActiveQueries(ctx)
				if err != nil {
					return false
				}
				for _, q := range qs {
					if q.App == app && q.Database == database {
						return true
					}
				}
				return false
			}
		}
		Eventually(sees(sa, appA, a.Name)).Should(BeTrue())
		Eventually(sees(sb, appB, b.Name)).Should(BeTrue())

		// The pollers are the sessions' own.
		sa.Start()
		sb.Start()
		Eventually(func() bool { _, ok := sb.Poller.Latest(); return ok }, 5*time.Second).Should(BeTrue())

		Expect(sa.Close()).To(Succeed())
		// Closing one session leaves the other working.
		Expect(currentDatabase(sb)).To(Equal(b.Name))
	})

	It("reports a database that does not exist as a failure and leaves nothing open", func() {
		_, err := session.Opener{}.Open(ctx, session.Spec{Name: "it", Profile: prof, Database: pgtest.UniqueName("nope")})
		Expect(err).To(HaveOccurred())
	})
})
