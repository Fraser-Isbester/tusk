package render

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ = Describe("Rules", func() {
	// rule is an enabled rule with a cooldown, changed by edit.
	rule := func(edit func(*rules.Rule)) rules.Rule {
		r := rules.Rule{
			Name: "slow", Enabled: true, Resource: rules.ResourceQuery,
			Expression: "duration > duration('30s')", Action: &rules.CancelAction{}, Cooldown: 90 * time.Second,
		}
		if edit != nil {
			edit(&r)
		}
		return r
	}
	cells := func(r Rules, rule rules.Rule) (texts []string, colors []tcell.Color) {
		var row model1.Row
		Expect(r.Render(rule, &row)).To(BeTrue())
		for _, c := range row.Cells {
			texts, colors = append(texts, c.Text), append(colors, c.Color)
		}
		return texts, colors
	}
	violation := func(name string) rules.Violation { return rules.Violation{RuleName: name} }

	It("gives the spare width to the expression", func() {
		Expect(Rules{}.Header()).To(Equal(model1.Header{
			{Name: "NAME"}, {Name: "RESOURCE"}, {Name: "EXPRESSION", Expand: true},
			{Name: "ACTION"}, {Name: "COOLDOWN"}, {Name: "STATUS"}, {Name: "BREACHES"},
		}))
	})

	It("shows an enabled rule as active, its expression dim", func() {
		texts, colors := cells(Rules{}, rule(nil))
		Expect(texts).To(Equal([]string{"slow", "query", "duration > duration('30s')", "cancel", "1m30s", "active", "0"}))
		Expect(colors).To(Equal([]tcell.Color{
			theme.ColorFg, theme.ColorFg, theme.ColorDim, theme.ColorFg, theme.ColorFg, theme.ColorGreen, theme.ColorFg,
		}))
	})

	It("shows a rule without a cooldown as two dashes", func() {
		texts, _ := cells(Rules{}, rule(func(r *rules.Rule) { r.Cooldown = 0 }))
		Expect(texts[4]).To(Equal("--"))
	})

	It("shows a dry-run rule as such, in yellow", func() {
		texts, colors := cells(Rules{}, rule(func(r *rules.Rule) { r.DryRun = true }))
		Expect(texts[5]).To(Equal("dry-run"))
		Expect(colors).To(Equal([]tcell.Color{
			theme.ColorFg, theme.ColorFg, theme.ColorDim, theme.ColorFg, theme.ColorFg, theme.ColorYellow, theme.ColorFg,
		}))
	})

	It("dims a disabled rule, dry-run or not, but not its breaches", func() {
		for _, dryRun := range []bool{false, true} {
			texts, colors := cells(Rules{}, rule(func(r *rules.Rule) { r.Enabled, r.DryRun = false, dryRun }))
			Expect(texts[5]).To(Equal("disabled"))
			Expect(colors).To(Equal([]tcell.Color{
				theme.ColorDim, theme.ColorDim, theme.ColorDim, theme.ColorDim, theme.ColorDim, theme.ColorDim, theme.ColorFg,
			}))
		}
	})

	It("counts a rule's breaches by its name", func() {
		r := Rules{Recent: []rules.Violation{violation("slow"), violation("other"), violation("slow")}}
		texts, colors := cells(r, rule(nil))
		Expect(texts[6]).To(Equal("2"))
		Expect(colors[6]).To(Equal(theme.ColorFg))
	})

	It("says how many breaches are open, in red, on a disabled rule too", func() {
		r := Rules{
			Recent:   []rules.Violation{violation("slow"), violation("slow"), violation("slow"), violation("other")},
			Violated: map[int]rules.Violation{11: violation("slow"), 12: violation("other"), 13: violation("slow")},
		}
		for _, enabled := range []bool{true, false} {
			texts, colors := cells(r, rule(func(r *rules.Rule) { r.Enabled = enabled }))
			Expect(texts[6]).To(Equal("3 (2 active)"))
			Expect(colors[6]).To(Equal(theme.ColorRed))
		}
	})

	Describe("a long expression", func() {
		expression := func(s string) string {
			texts, _ := cells(Rules{}, rule(func(r *rules.Rule) { r.Expression = s }))
			return texts[2]
		}

		It("is kept whole up to 80 bytes", func() {
			whole := strings.Repeat("a", 80)
			Expect(expression(whole)).To(Equal(whole))
		})

		It("is cut to 80 bytes, the last three an ellipsis", func() {
			Expect(expression(strings.Repeat("a", 81))).To(Equal(strings.Repeat("a", 77) + "..."))
		})

		// The cut has always counted bytes, so text that would fit by its
		// characters is cut all the same.
		It("is measured in bytes, not characters", func() {
			accented := strings.Repeat("é", 50)
			Expect(expression(accented)).To(Equal(accented[:77] + "..."))
		})
	})
})
