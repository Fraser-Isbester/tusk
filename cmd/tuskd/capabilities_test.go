package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("capabilityWarnings", func() {
	disabled := false
	ruleCfgs := []rules.RuleConfig{
		{Name: "kill-idle", Action: "terminate"},
		{Name: "cancel-slow", Action: "cancel"},
		{Name: "off", Action: "terminate", Enabled: &disabled},
		{Name: "just-log", Action: "log"},
	}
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
