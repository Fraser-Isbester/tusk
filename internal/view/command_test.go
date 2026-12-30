package view

import (
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
)

var _ = Describe("CommandRegistry.Match", func() {
	r := NewCommandRegistry()

	DescribeTable("resolves a unique prefix of a name or alias to its view",
		func(in, view string) {
			got, ok := r.Match(in)
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(view))
		},
		Entry("full name", "queries", "queries"),
		Entry("alias", "q", "queries"),
		Entry("several aliases of one command are not ambiguous", "tx", "transactions"),
		Entry("prefix", "tab", "tables"),
		Entry("trimmed and case-insensitive", "  LOCKS ", "locks"),
		Entry("index alias", "idx", "indexes"),
		Entry("sessions alias", "conn", "sessions"),
		Entry("rules vs roles", "ru", "rules"),
		Entry("violations", "v", "violations"),
		Entry("slow", "slow", "slow"),
		Entry("slow aliases", "statements", "slow"),
		Entry("slow prefix", "sl", "slow"),
		Entry("databases", "db", "databases"),
		Entry("databases prefix", "d", "databases"),
		Entry("roles", "roles", "roles"),
		Entry("roles prefix", "ro", "roles"),
		Entry("replication", "replication", "replication"),
		Entry("replication alias repl", "repl", "replication"),
		Entry("replication alias wal", "wal", "replication"),
		Entry("replication prefix", "rep", "replication"),
		Entry("replication prefix of an alias", "w", "replication"),
		Entry("maintenance", "maintenance", "maintenance"),
		Entry("maintenance alias vacuum", "vacuum", "maintenance"),
		Entry("maintenance alias bloat", "bloat", "maintenance"),
		Entry("maintenance alias maint", "maint", "maintenance"),
		Entry("maintenance prefix", "mai", "maintenance"),
		Entry("m", "m", "maintenance"),
		Entry("ro stays roles though replication now exists", "ro", "roles"),
		Entry("r stays rules though roles now exists", "r", "rules"),
		Entry("s stays sessions though slow now exists", "s", "sessions"),
	)

	DescribeTable("rejects ambiguous, empty, and unknown input",
		func(in string) {
			got, ok := r.Match(in)
			Expect(ok).To(BeFalse())
			Expect(got).To(BeEmpty())
		},
		Entry("t: tables or transactions", "t"),
		Entry("st: statements is slow, but stmts too: unique", "stx"),
		Entry("empty", ""),
		Entry("whitespace", "   "),
		Entry("unknown", "dashboard"),
		Entry("longer than any name", "queriesx"),
	)

	It("maps every command to a view the app registers", func() {
		// A typo in a ViewName silently breaks :command navigation.
		a := &App{app: tview.NewApplication(), viewMap: map[string]View{}, queryHistory: client.NewQueryHistory(1), db: &clienttest.Fake{}}
		a.buildLayout()
		a.registerViews() // constructors only; nothing is started or queried
		for _, c := range r.commands {
			Expect(a.viewMap).To(HaveKey(c.ViewName), c.Name)
		}
	})
})
