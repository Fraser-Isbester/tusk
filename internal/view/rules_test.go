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

var _ = Describe("rules view", func() {
	// compile builds rules, named names, that every running query breaks.
	compile := func(names ...string) []rules.Rule {
		configs := make([]rules.RuleConfig, 0, len(names))
		for _, name := range names {
			configs = append(configs, rules.RuleConfig{Name: name, Resource: "query", When: "true", Action: "log"})
		}
		built, err := rules.BuildRules(configs, false)
		Expect(err).NotTo(HaveOccurred())
		return built
	}
	engineWith := func(names ...string) *rules.Engine {
		return rules.NewEngine(compile(names...), &clienttest.Fake{}, rules.WithSafety(rules.Safety{}))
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
	names := func(v *Rules) []string {
		var out []string
		for row := 1; row < v.table.GetRowCount(); row++ {
			out = append(out, v.table.GetCell(row, 0).Text)
		}
		return out
	}
	cursor := func(v *Rules) int {
		row, _ := v.table.GetSelection()
		return row
	}
	colorOf := func(cell *tview.TableCell) tcell.Color {
		color, _, _ := cell.Style.Decompose()
		return color
	}
	// expectNote requires the body to be one dim line that can not be selected
	// and keeps to its own width.
	expectNote := func(v *Rules, text string) {
		GinkgoHelper()
		Expect(v.table.GetRowCount()).To(Equal(2))
		note := v.table.GetCell(1, 0)
		Expect(note.Text).To(Equal(text))
		Expect(colorOf(note)).To(Equal(theme.ColorDim))
		Expect(note.NotSelectable).To(BeTrue())
		Expect(note.Expansion).To(BeZero())
	}

	Context("without an engine", func() {
		It("says so, counts nothing and names no rule", func() {
			v := NewRulesView(nil, nil)
			v.render()
			expectNote(v, "No rules engine configured")
			Expect(v.ItemCount()).To(BeZero())
			_, ok := v.SelectedRule()
			Expect(ok).To(BeFalse())
		})

		It("shows the rules of an engine attached later", func() {
			v := NewRulesView(nil, nil)
			v.render()
			v.SetEngine(engineWith("a", "b"))
			Expect(v.ItemCount()).To(Equal(2))
			v.render()
			Expect(names(v)).To(Equal([]string{"a", "b"}))
		})
	})

	It("says where rules come from when the engine has none", func() {
		v := NewRulesView(engineWith(), nil)
		v.render()
		expectNote(v, "No rules configured — add rules to your profile in ~/.config/tusk/config.yaml")
	})

	It("lists the rules in the engine's order and starts on the first", func() {
		v := NewRulesView(engineWith("b", "a", "c"), nil)
		v.render()
		Expect(names(v)).To(Equal([]string{"b", "a", "c"}))
		Expect(cursor(v)).To(Equal(1))
		name, ok := v.SelectedRule()
		Expect(ok).To(BeTrue())
		Expect(name).To(Equal("b"))
	})

	It("keeps the cursor on its row number, and returns to the first rule when that row is gone", func() {
		engine := engineWith("a", "b", "c")
		v := NewRulesView(engine, nil)
		v.render()
		v.table.Select(3, 0)
		v.render()
		Expect(cursor(v)).To(Equal(3))

		engine.UpdateRules(compile("a", "b"))
		v.render()
		Expect(cursor(v)).To(Equal(1))
	})

	It("ignores a filter", func() {
		v := NewRulesView(engineWith("a", "b"), nil)
		v.render()
		v.SetFilter("b")
		v.render()
		Expect(names(v)).To(Equal([]string{"a", "b"}))
	})

	// The tab count is read before the first paint, and the rule keys act on
	// the engine's list: neither waits for the table to catch up.
	It("counts and names the engine's rules as they are now, not as painted", func() {
		engine := engineWith("a", "b")
		v := NewRulesView(engine, nil)
		Expect(v.ItemCount()).To(Equal(2))
		v.render()

		engine.UpdateRules(compile("c"))
		Expect(names(v)).To(Equal([]string{"a", "b"}))
		Expect(v.ItemCount()).To(Equal(1))
		name, ok := v.SelectedRule()
		Expect(ok).To(BeTrue())
		Expect(name).To(Equal("c"))

		v.table.Select(2, 0)
		_, ok = v.SelectedRule()
		Expect(ok).To(BeFalse())
	})

	It("shows a rule's breaches as they are at each paint", func() {
		engine := engineWith("a")
		v := NewRulesView(engine, nil)
		see(engine, 1, 2)
		v.render()
		breaches := v.table.GetCell(1, 6)
		Expect(breaches.Text).To(Equal("2 (2 active)"))
		Expect(colorOf(breaches)).To(Equal(theme.ColorRed))

		see(engine)
		v.render()
		breaches = v.table.GetCell(1, 6)
		Expect(breaches.Text).To(Equal("2"))
		Expect(colorOf(breaches)).To(Equal(theme.ColorFg))
	})

	It("leaves the table's keys to the App", func() {
		v := NewRulesView(engineWith("a"), nil)
		v.render()
		Expect(v.table.GetInputCapture()).To(BeNil())
	})
})
