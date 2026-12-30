package rules_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// A read-only profile end to end: a terminate rule matches a real session,
// stays an annotation, and firing it by hand leaves the session running.
var _ = Describe("Read-only profile against PostgreSQL", Label("integration"), func() {
	It("never signals the session, automatically or by manual action", func() {
		ctx := context.Background()
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		tmp, err := pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })

		database, err := client.New(tmp.DSN, client.WithReadOnly())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)

		app := pgtest.UniqueName("ro_engine")
		victim, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		pid := int(victim.PgConn().PID()) // before Background owns the conn
		sleepCtx, stop := context.WithCancel(ctx)
		done := pgtest.Background(sleepCtx, victim, "SELECT pg_sleep(60)")
		DeferCleanup(func() {
			// End the sleep from the client side, wait for it, then close.
			stop()
			for range done {
			}
			_ = victim.Close(context.Background())
		})

		built, err := rules.BuildRules([]rules.RuleConfig{{
			Name: "kill", Resource: "query", Action: "terminate", When: "app == '" + app + "'",
		}}, true)
		Expect(err).NotTo(HaveOccurred())
		engine := rules.NewEngine(built, database, rules.EngineOptions(rules.DefaultSafety(), true)...)

		var v rules.Violation
		Eventually(func() bool {
			qs, err := database.GetActiveQueries(ctx)
			Expect(err).NotTo(HaveOccurred())
			engine.Evaluate(ctx, rules.Snapshot{Queries: qs})
			for _, got := range engine.RecentViolations() {
				if got.Target.Backend.PID == pid {
					v = got
					return true
				}
			}
			return false
		}).WithTimeout(5 * time.Second).Should(BeTrue())
		Expect(v.DryRun).To(BeTrue())

		Expect(engine.ManualAction(v.ID())).To(ContainSubstring("blocked by guard readonly"))

		Consistently(done).WithTimeout(2 * time.Second).ShouldNot(Receive())
		var n int
		Expect(database.Pool().QueryRow(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND state = 'active'", pid).Scan(&n)).To(Succeed())
		Expect(n).To(Equal(1))
		for _, e := range engine.RecentViolations()[0].Events {
			Expect(e.Kind).NotTo(Equal(rules.EventSent))
		}
	})
})
