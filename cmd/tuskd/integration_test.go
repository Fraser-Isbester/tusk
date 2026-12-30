package main

import (
	"context"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// countingSource is safe for concurrent use, unlike fakeSource.
type countingSource struct{ calls atomic.Int32 }

func (c *countingSource) GetActiveQueries(context.Context) ([]client.Query, error) {
	c.calls.Add(1)
	return nil, nil
}
func (c *countingSource) GetTransactions(context.Context) ([]client.Transaction, error) {
	return nil, nil
}
func (c *countingSource) GetLocks(context.Context) ([]client.Lock, error) { return nil, nil }

var _ = Describe("runDaemon polling", func() {
	It("re-evaluates on every tick until canceled", func() {
		src := &countingSource{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- runDaemon(ctx, rules.NewEngine(nil, nil, rules.WithRetention(time.Minute, 10)), src, 10*time.Millisecond, nil)
		}()

		Eventually(src.calls.Load).WithTimeout(2 * time.Second).Should(BeNumerically(">=", 3))
		cancel()
		Eventually(done).WithTimeout(2 * time.Second).Should(Receive(BeNil()))
	})
})

var _ = Describe("tuskd against PostgreSQL", Label("integration"), func() {
	It("enforces a terminate rule on a live idle-in-transaction session, then shuts down cleanly", func() {
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		ctx := context.Background()
		tmp, err := pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })

		database, err := client.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)

		app := pgtest.UniqueName("tuskd_victim")
		victimDSN, err := tmp.CreateRole(ctx, "tuskd_role")
		Expect(err).NotTo(HaveOccurred())
		victim, err := pgtest.Client(ctx, victimDSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = victim.Close(context.Background()) })
		_, err = victim.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		pid := int(victim.PgConn().PID())

		// Same path as main(): YAML-shaped config -> BuildRules -> Engine.
		compiled, err := rules.BuildRules([]rules.RuleConfig{{
			Name: "kill-idle-in-txn", Resource: "transaction", Action: "terminate",
			When: "app == '" + app + "' && state == 'idle in transaction'",
		}}, false)
		Expect(err).NotTo(HaveOccurred())
		engine := rules.NewEngine(compiled, database, rules.WithRetention(5*time.Minute, 1000))

		dctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- runDaemon(dctx, engine, database, 50*time.Millisecond, nil) }()
		DeferCleanup(cancel)

		Eventually(func() ([]client.Transaction, error) { return database.GetTransactions(ctx) }).
			WithTimeout(10 * time.Second).Should(Not(ContainElement(HaveField("PID", pid))))
		_, err = victim.Exec(ctx, "SELECT 1")
		Expect(err).To(HaveOccurred())

		// Cancel only once the engine has recorded the outcome: the PID vanishing
		// from pg_stat_activity can be seen before the signal's reply is read.
		Eventually(func() []rules.ViolationEvent {
			for _, v := range engine.RecentViolations() {
				if v.Target.Backend.PID == pid {
					return v.Events
				}
			}
			return nil
		}).WithTimeout(10 * time.Second).Should(ContainElement(HaveField("Kind", rules.EventSent)))

		cancel()
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(BeNil()))

		vs := engine.RecentViolations()
		Expect(vs).NotTo(BeEmpty())
		Expect(vs[0].Target.Backend.PID).To(Equal(pid))
		Expect(vs[0].Events).To(ContainElement(HaveField("Kind", rules.EventSent)))
	})
})
