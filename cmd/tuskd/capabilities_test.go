package main

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// hookExec is a gated action that signals nothing, like a webhook would be.
type hookExec struct{}

func (hookExec) Name() string                                        { return "webhook" }
func (hookExec) Execute(context.Context, db.Source, db.Target) error { return nil }

var _ = Describe("capabilityWarnings", func() {
	disabled := false
	compiled, err := rules.BuildRules([]rules.RuleConfig{
		{Name: "kill-idle", Resource: "query", When: "true", Action: "terminate"},
		{Name: "cancel-slow", Resource: "query", When: "true", Action: "cancel"},
		{Name: "off", Resource: "query", When: "true", Action: "terminate", Enabled: &disabled},
		{Name: "just-log", Resource: "query", When: "true", Action: "log"},
		{Name: "hook", Resource: "query", When: "true", Action: "log"},
	}, false)
	if err != nil {
		panic(err)
	}
	compiled[4].Action = hookExec{}
	ruleCfgs := compiled
	full := db.Capabilities{User: "tusk", ReadAllStats: true, SignalBackend: true, StatStatements: db.StatStatementsOK}

	It("logs nothing when fully capable", func() {
		Expect(capabilityWarnings(full, ruleCfgs)).To(BeEmpty())
	})

	It("logs one problems line and names enabled kill rules when signaling is missing", func() {
		c := full
		c.SignalBackend = false
		lines := capabilityWarnings(c, ruleCfgs)
		Expect(lines).To(HaveLen(2))
		Expect(lines[0]).To(ContainSubstring(`msg="degraded capabilities"`))
		Expect(lines[0]).To(ContainSubstring("pg_signal_backend"))
		Expect(lines[1]).To(ContainSubstring(`rules="kill-idle,cancel-slow"`))
		Expect(lines[1]).NotTo(ContainSubstring("off"))
		Expect(lines[1]).NotTo(ContainSubstring("hook"), "a gated action that does not signal needs no pg_signal_backend")
		Expect(lines[1]).To(ContainSubstring(`GRANT pg_signal_backend TO \"tusk\";`))
	})

	It("does not single out kill rules when only stats are missing", func() {
		c := full
		c.ReadAllStats = false
		Expect(capabilityWarnings(c, ruleCfgs)).To(HaveLen(1))
	})

	It("does not warn about kill rules for a superuser", func() {
		c := db.Capabilities{User: "root", Superuser: true, ReadAllStats: true, SignalBackend: true, StatStatements: db.StatStatementsMissing}
		Expect(capabilityWarnings(c, ruleCfgs)).To(HaveLen(1))
	})
})
