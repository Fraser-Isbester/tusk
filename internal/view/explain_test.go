package view

import (
	"errors"

	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("explain targets", func() {
	It("takes a query's text and database from pg_stat_activity", func() {
		q := client.Query{ResourceBase: client.ResourceBase{PID: 4, State: "active", Database: "shop"}, QueryText: "SELECT 1"}
		t, err := QueryExplainTarget(q)
		Expect(err).NotTo(HaveOccurred())
		Expect(t.Req).To(Equal(client.ExplainRequest{SQL: "SELECT 1", Database: "shop", Source: client.FromActivity}))
		Expect(t.Title).To(Equal("PID 4"))
	})

	It("says an idle session's statement is its last one", func() {
		q := client.Query{ResourceBase: client.ResourceBase{PID: 4, State: "idle", Database: "shop"}, QueryText: "SELECT 1"}
		t, _ := QueryExplainTarget(q)
		Expect(t.Title).To(ContainSubstring("last statement"))
	})

	It("takes a transaction's current statement", func() {
		t, err := TransactionExplainTarget(client.Transaction{ResourceBase: client.ResourceBase{PID: 9, Database: "shop", State: "active"}, QueryText: "DELETE FROM t"})
		Expect(err).NotTo(HaveOccurred())
		Expect(t.Req.SQL).To(Equal("DELETE FROM t"))
		Expect(t.Req.Source).To(Equal(client.FromActivity))
	})

	It("takes a slow statement's normalized text as statements-sourced", func() {
		t, err := SlowQueryExplainTarget(client.SlowQuery{QueryID: 12, Query: "SELECT $1", Database: "shop"})
		Expect(err).NotTo(HaveOccurred())
		Expect(t.Req).To(Equal(client.ExplainRequest{SQL: "SELECT $1", Database: "shop", Source: client.FromStatements}))
		Expect(t.Title).To(ContainSubstring("12"))
	})

	It("has nothing to explain without text, or when the server hid it", func() {
		_, err := QueryExplainTarget(client.Query{})
		Expect(err).To(MatchError(ErrNothingToExplain))
		_, err = SlowQueryExplainTarget(client.SlowQuery{Query: client.InsufficientPrivilegeText})
		Expect(err).To(MatchError(ContainSubstring("hides this statement's text")))
	})

	It("is offered by detail pages that carry a statement, and not by those that do not", func() {
		d := &DetailView{Flex: tview.NewFlex()}
		_, err := d.ExplainTarget()
		Expect(err).To(MatchError(ErrNothingToExplain))
		d.explain = func() (ExplainTarget, error) { return ExplainTarget{Title: "x"}, nil }
		t, err := d.ExplainTarget()
		Expect(err).NotTo(HaveOccurred())
		Expect(t.Title).To(Equal("x"))
	})
})

var _ = Describe("highlightPlan", func() {
	It("colors node names and costs, and labels", func() {
		out := highlightPlan("Seq Scan on t  (cost=0.00..1.20 rows=20 width=36)\n  Filter: (id = 3)")
		Expect(out).To(ContainSubstring("[#00D7FF::b]Seq Scan on t[-:-:-]"))
		Expect(out).To(ContainSubstring("[#808080]  (cost=0.00..1.20 rows=20 width=36)[-]"))
		Expect(out).To(ContainSubstring("[#D78700]Filter:[-] (id = 3)"))
	})

	It("keeps the arrow and indent of child nodes outside the color", func() {
		out := highlightPlan("  ->  Index Scan using t_pkey on t  (cost=0.1..2 rows=1 width=4)")
		Expect(out).To(HavePrefix("  ->  [#00D7FF::b]Index Scan using t_pkey on t"))
	})

	It("cannot be made to inject a tag by a plan containing brackets", func() {
		plan := "Index Scan on t  (cost=0..1 rows=1 width=1)\n  Index Cond: (a = '[red]x[-]')\n  Filter: ((b)::text = '[::b]')"
		out := highlightPlan(plan)
		tv := tview.NewTextView().SetDynamicColors(true)
		tv.SetText(out)
		Expect(tv.GetText(true)).To(Equal(plan), "what is shown is exactly the plan")
	})

	It("passes lines it does not understand through, escaped", func() {
		out := highlightPlan("[red]")
		tv := tview.NewTextView().SetDynamicColors(true)
		tv.SetText(out)
		Expect(tv.GetText(true)).To(Equal("[red]"))
	})
})

var _ = Describe("explainErrorText", func() {
	It("shows a refusal's message as an explanation", func() {
		out := explainErrorText(&client.ExplainRefusal{Reason: client.RefuseMultiple, Message: "two [red] statements"})
		tv := tview.NewTextView().SetDynamicColors(true)
		tv.SetText(out)
		Expect(tv.GetText(true)).To(And(ContainSubstring("Not explained"), ContainSubstring("two [red] statements")))
	})

	It("never echoes an unclassified error's wording past the sanitized form", func() {
		out := explainErrorText(errors.New("password=hunter2 at host"))
		Expect(out).NotTo(ContainSubstring("hunter2"))
	})
})
