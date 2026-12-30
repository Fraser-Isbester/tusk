package view

import (
	"context"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ = Describe("violations view", func() {
	// engineWith returns an engine whose rules, named names, every running
	// query breaks.
	engineWith := func(names ...string) *rules.Engine {
		configs := make([]rules.RuleConfig, 0, len(names))
		for _, name := range names {
			configs = append(configs, rules.RuleConfig{Name: name, Resource: "query", When: "true", Action: "log"})
		}
		built, err := rules.BuildRules(configs, false)
		Expect(err).NotTo(HaveOccurred())
		return rules.NewEngine(built, &clienttest.Fake{}, rules.WithSafety(rules.Safety{}))
	}
	// see shows the engine one tick on which the backends pids run a query.
	see := func(engine *rules.Engine, pids ...int) {
		began := time.Unix(1_700_000_000, 0)
		queries := make([]client.Query, 0, len(pids))
		for _, pid := range pids {
			queries = append(queries, client.Query{
				ResourceBase: client.ResourceBase{PID: pid, State: "active", BackendType: "client backend", User: "app", BackendStart: began},
				QueryStart:   began,
			})
		}
		engine.Evaluate(context.Background(), rules.Snapshot{Queries: queries})
	}
	// column returns the texts of one column of the body.
	column := func(v *Violations, col int) []string {
		var out []string
		for row := 1; row < v.table.GetRowCount(); row++ {
			out = append(out, v.table.GetCell(row, col).Text)
		}
		return out
	}
	const ruleCol, pidCol = 1, 2
	cursor := func(v *Violations) int {
		row, _ := v.table.GetSelection()
		return row
	}
	// expectNote requires the body to be one dim line that can not be selected
	// and keeps to its own width.
	expectNote := func(v *Violations, text string) {
		GinkgoHelper()
		Expect(v.table.GetRowCount()).To(Equal(2))
		note := v.table.GetCell(1, 0)
		Expect(note.Text).To(Equal(text))
		color, _, _ := note.Style.Decompose()
		Expect(color).To(Equal(theme.ColorDim))
		Expect(note.NotSelectable).To(BeTrue())
		Expect(note.Expansion).To(BeZero())
	}

	Context("without an engine", func() {
		It("says so, counts nothing and selects nothing", func() {
			v := NewViolationsView(nil, nil)
			v.render()
			expectNote(v, "No rules engine configured")
			Expect(v.ItemCount()).To(BeZero())
			_, ok := v.SelectedViolation()
			Expect(ok).To(BeFalse())
		})

		It("shows the violations of an engine attached later", func() {
			v := NewViolationsView(nil, nil)
			v.render()
			engine := engineWith("slow")
			see(engine, 7)
			v.SetEngine(engine)
			Expect(v.ItemCount()).To(Equal(1))
			v.render()
			Expect(column(v, pidCol)).To(Equal([]string{"7"}))
		})
	})

	It("says that nothing was recorded", func() {
		v := NewViolationsView(engineWith("slow"), nil)
		v.render()
		expectNote(v, "No violations recorded")
	})

	It("lists the newest violation first", func() {
		engine := engineWith("slow")
		see(engine, 1)
		see(engine, 1, 2)
		v := NewViolationsView(engine, nil)
		v.render()
		Expect(column(v, pidCol)).To(Equal([]string{"2", "1"}))
	})

	Describe("the filter", func() {
		var v *Violations

		BeforeEach(func() {
			engine := engineWith("slow-query", "Long-Tx")
			see(engine, 1)
			v = NewViolationsView(engine, nil)
			v.render()
			Expect(column(v, ruleCol)).To(ConsistOf("slow-query", "Long-Tx"))
		})

		It("waits for the next paint", func() {
			v.SetFilter("long")
			Expect(column(v, ruleCol)).To(ConsistOf("slow-query", "Long-Tx"))
			v.render()
			Expect(column(v, ruleCol)).To(Equal([]string{"Long-Tx"}))
		})

		It("is part of a rule's name, in any case", func() {
			v.SetFilter("W-QUE")
			v.render()
			Expect(column(v, ruleCol)).To(Equal([]string{"slow-query"}))
		})

		It("matches nothing else a row shows", func() {
			v.SetFilter("log")
			v.render()
			expectNote(v, `No violations for "log"`)
		})

		// A rule name is free text, so none of the usual filter syntax applies:
		// "!long" asks for that name, not for every rule but Long-Tx.
		It("is taken as it stands", func() {
			v.SetFilter("!long")
			v.render()
			expectNote(v, `No violations for "!long"`)
		})

		It("hides nothing from the count", func() {
			v.SetFilter("long")
			v.render()
			Expect(v.ItemCount()).To(Equal(2))
		})
	})

	Describe("the cursor", func() {
		It("keeps its row number, not its violation, as violations arrive", func() {
			engine := engineWith("slow")
			see(engine, 1)
			v := NewViolationsView(engine, nil)
			v.render()
			v.table.Select(1, 0)
			selected, ok := v.SelectedViolation()
			Expect(ok).To(BeTrue())
			Expect(selected.Target.Backend.PID).To(Equal(1))

			see(engine, 1, 2)
			v.render()
			Expect(cursor(v)).To(Equal(1))
			selected, ok = v.SelectedViolation()
			Expect(ok).To(BeTrue())
			Expect(selected.Target.Backend.PID).To(Equal(2))
		})

		It("is on the violation drawn there, whatever the engine has recorded since", func() {
			engine := engineWith("slow")
			see(engine, 1)
			v := NewViolationsView(engine, nil)
			v.render()
			v.table.Select(1, 0)

			see(engine, 1, 2)
			Expect(v.ItemCount()).To(Equal(2))
			selected, ok := v.SelectedViolation()
			Expect(ok).To(BeTrue())
			Expect(selected.Target.Backend.PID).To(Equal(1))
		})

		// Unlike the rules table, this one never moves the cursor to a row of
		// its own choosing.
		It("is not moved to another violation when its row is gone", func() {
			engine := engineWith("slow-query", "Long-Tx")
			see(engine, 1)
			v := NewViolationsView(engine, nil)
			v.render()
			v.table.Select(2, 0)

			v.SetFilter("long")
			v.render()
			Expect(column(v, ruleCol)).To(Equal([]string{"Long-Tx"}))
			Expect(cursor(v)).To(Equal(2))
			_, ok := v.SelectedViolation()
			Expect(ok).To(BeFalse())
		})
	})

	It("answers Enter with the violation under the cursor", func() {
		engine := engineWith("slow")
		see(engine, 1)
		see(engine, 1, 2)
		v := NewViolationsView(engine, nil)
		var opened []int
		v.SetOnSelect(func(viol rules.Violation) { opened = append(opened, viol.Target.Backend.PID) })
		v.render()
		v.table.Select(2, 0)
		v.table.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
		Expect(opened).To(Equal([]int{1}))
	})

	It("installs no keys of its own", func() {
		v := NewViolationsView(engineWith("slow"), nil)
		v.render()
		Expect(v.table.GetInputCapture()).To(BeNil())
	})
})
