package client_test

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("Capabilities.Problems", func() {
	full := client.Capabilities{
		User: "tusk", ReadAllStats: true, SignalBackend: true,
		StatStatements: client.StatStatementsOK, ServerVersionNum: 160000,
	}

	features := func(ps []client.Problem) []string {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.Feature)
		}
		return out
	}

	It("is empty when fully capable", func() {
		Expect(full.Problems()).To(BeEmpty())
	})

	It("reports only the missing stats privilege", func() {
		c := full
		c.ReadAllStats = false
		ps := c.Problems()
		Expect(ps).To(HaveLen(1))
		Expect(ps[0].Feature).To(ContainSubstring("pg_read_all_stats"))
		Expect(ps[0].Impact).NotTo(BeEmpty())
		Expect(ps[0].Fix).To(Equal(`GRANT pg_read_all_stats TO "tusk";`))
	})

	It("reports only the missing signal privilege", func() {
		c := full
		c.SignalBackend = false
		ps := c.Problems()
		Expect(ps).To(HaveLen(1))
		Expect(ps[0].Fix).To(Equal(`GRANT pg_signal_backend TO "tusk";`))
	})

	It("reports both privileges for a role with no grants", func() {
		c := client.Capabilities{User: "nobody", StatStatements: client.StatStatementsOK}
		Expect(features(c.Problems())).To(HaveLen(2))
	})

	DescribeTable("pg_stat_statements states",
		func(state client.StatStatementsState, fixContains string) {
			c := full
			c.StatStatements = state
			ps := c.Problems()
			Expect(ps).To(HaveLen(1))
			Expect(ps[0].Feature).To(ContainSubstring("pg_stat_statements"))
			Expect(ps[0].Fix).To(ContainSubstring(fixContains))
		},
		Entry("missing", client.StatStatementsMissing, "CREATE EXTENSION"),
		Entry("not preloaded", client.StatStatementsNotPreloaded, "shared_preload_libraries"),
		Entry("unreadable", client.StatStatementsUnreadable, `GRANT pg_read_all_stats TO "tusk";`),
	)

	It("does not treat standby mode as a problem", func() {
		c := full
		c.InRecovery = true
		Expect(c.Problems()).To(BeEmpty())
	})

	It("lists every feature as a check, healthy or not", func() {
		Expect(full.Checks()).To(HaveLen(3))
		Expect(full.Checks()).To(HaveEach(HaveField("OK", true)))
	})

	DescribeTable("identifier quoting in the fix",
		func(user, quoted string) {
			c := client.Capabilities{User: user, StatStatements: client.StatStatementsOK}
			fixes := make([]string, 0, 3)
			for _, p := range c.Problems() {
				fixes = append(fixes, p.Fix)
			}
			Expect(fixes).To(ContainElement("GRANT pg_signal_backend TO " + quoted + ";"))
		},
		Entry("plain", "tusk", `"tusk"`),
		Entry("mixed case", "TuskMonitor", `"TuskMonitor"`),
		Entry("space and dash", "my role-1", `"my role-1"`),
		Entry("embedded quote", `ev"il`, `"ev""il"`),
		Entry("injection attempt", `x"; DROP ROLE y; --`, `"x""; DROP ROLE y; --"`),
		Entry("reserved word", "user", `"user"`),
	)
})

var _ = Describe("signal error classification", func() {
	// Exercised through the exported sentinel; the pool-backed paths are
	// covered by the integration specs. Here we only pin the SQLSTATE contract.
	It("treats 42501 as insufficient privilege and does not use message text", func() {
		pgErr := &pgconn.PgError{Code: "42501", Message: "completely different words"}
		Expect(errors.Is(client.SignalErrorForTest("cancel", 1, pgErr), client.ErrInsufficientPrivilege)).To(BeTrue())

		other := &pgconn.PgError{Code: "57014", Message: "permission denied"}
		Expect(errors.Is(client.SignalErrorForTest("cancel", 1, other), client.ErrInsufficientPrivilege)).To(BeFalse())
		Expect(errors.Is(client.SignalErrorForTest("cancel", 1, other), other)).To(BeTrue())
	})
})
