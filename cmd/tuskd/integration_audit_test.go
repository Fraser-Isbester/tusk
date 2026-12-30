package main

import (
	"context"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("tuskd --audit-required against PostgreSQL", Label("integration"), func() {
	It("leaves the victim alone while the audit log is unwritable and terminates it after recovery", func() {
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

		app := pgtest.UniqueName("tuskd_audit_victim")
		// A plain role: the default blast-radius guards never signal superusers.
		victimDSN, err := tmp.CreateRole(ctx, "tuskd_audit_role")
		Expect(err).NotTo(HaveOccurred())
		victim, err := pgtest.Client(ctx, victimDSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = victim.Close(context.Background()) })
		_, err = victim.Exec(ctx, "BEGIN; SELECT 1")
		Expect(err).NotTo(HaveOccurred())
		pid := int(victim.PgConn().PID())

		compiled, err := rules.BuildRules([]rules.RuleConfig{{
			Name: "kill-idle-in-txn", Resource: "transaction", Action: "terminate",
			When: "app == '" + app + "' && state == 'idle in transaction'",
		}}, false)
		Expect(err).NotTo(HaveOccurred())

		// The audit destination is a stub (no reliance on file permissions,
		// which root bypasses) whose writes fail on demand.
		file := &faultyAudit{}
		file.fail(errors.New("no space left on device"))
		tel := newTelemetry(time.Now, 50*time.Millisecond)
		aw := wireAudit(tel, file, nil, true, audit.WithProbeInterval(20*time.Millisecond))
		engine := rules.NewEngine(compiled, database, rules.WithRetention(5*time.Minute, 1000), rules.WithActionGate(aw.gate))
		engine.SetEventSink(multiSink{aw.sink, tel})
		tel.SetRules(engine.Rules())

		dctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- runDaemon(dctx, engine, database, 50*time.Millisecond, tel) }()
		DeferCleanup(cancel)

		// Several ticks go by with the rule matching and the log failing.
		Eventually(func() string { return scrape(tel) }).WithTimeout(10 * time.Second).
			Should(MatchRegexp(`result="blocked_audit"\} [3-9]`))
		var one int
		Expect(victim.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed(), "the victim must survive")
		Expect(file.text()).To(BeEmpty())

		file.fail(nil)
		Eventually(func() ([]client.Transaction, error) { return database.GetTransactions(ctx) }).
			WithTimeout(10 * time.Second).Should(Not(ContainElement(HaveField("PID", pid))))
		_, err = victim.Exec(ctx, "SELECT 1")
		Expect(err).To(HaveOccurred())

		cancel()
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(BeNil()))

		text := file.text()
		Expect(text).To(ContainSubstring(`"kind":"intent"`))
		Expect(strings.Index(text, `"kind":"intent"`)).To(BeNumerically("<", strings.Index(text, `"kind":"sent"`)))
	})
})
