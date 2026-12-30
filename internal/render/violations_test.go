package render

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ = Describe("Violations", func() {
	began := time.Date(2026, time.March, 4, 13, 5, 9, 7_000_000, time.UTC)

	// violation is an open violation of the rule "slow" on backend 4242 that
	// went through kinds, one event a second.
	violation := func(kinds ...rules.EventKind) rules.Violation {
		v := rules.Violation{
			RuleName: "slow", Expression: "duration > duration('30s')", ActionName: "cancel", Active: true,
			Target: client.BackendTarget(client.BackendID{PID: 4242}),
		}
		for i, kind := range kinds {
			v.Events = append(v.Events, rules.ViolationEvent{Time: began.Add(time.Duration(i) * time.Second), Kind: kind})
		}
		return v
	}
	render := func(v rules.Violation) model1.Row {
		var row model1.Row
		Expect(Violations{}.Render(v, &row)).To(BeTrue())
		return row
	}
	cells := func(v rules.Violation) (texts []string, colors []tcell.Color) {
		for _, c := range render(v).Cells {
			texts, colors = append(texts, c.Text), append(colors, c.Color)
		}
		return texts, colors
	}

	It("gives the spare width to the expression", func() {
		Expect(Violations{}.Header()).To(Equal(model1.Header{
			{Name: "TIME"}, {Name: "RULE"}, {Name: "PID"}, {Name: "EXPRESSION", Expand: true},
			{Name: "ACTION"}, {Name: "STATUS"}, {Name: "EVENTS"},
		}))
	})

	It("shows when the violation began, what its latest event is and how many it has", func() {
		texts, colors := cells(violation(rules.EventDetected, rules.EventAction, rules.EventSent))
		Expect(texts).To(Equal([]string{
			"13:05:09.007", "slow", "4242", "duration > duration('30s')", "cancel", "action sent", "3",
		}))
		Expect(colors).To(Equal([]tcell.Color{
			theme.ColorDim, theme.ColorFg, theme.ColorFg, theme.ColorDim, theme.ColorFg, theme.ColorRed, theme.ColorFg,
		}))
	})

	DescribeTable("colors the status of an open violation by its latest event",
		func(kind rules.EventKind, want tcell.Color) {
			texts, colors := cells(violation(rules.EventDetected, kind))
			Expect(texts[5]).To(Equal(string(kind)))
			Expect(colors[5]).To(Equal(want))
		},
		Entry("detected", rules.EventDetected, theme.ColorYellow),
		Entry("skipped", rules.EventSkipped, theme.ColorYellow),
		Entry("action triggered", rules.EventAction, theme.ColorLabel),
		Entry("action sent", rules.EventSent, theme.ColorRed),
		Entry("error", rules.EventError, theme.ColorRed),
		Entry("cooldown set", rules.EventCooldown, theme.ColorDim),
		Entry("closed", rules.EventClosed, theme.ColorDim),
	)

	It("dims a violation that has ended, its status too", func() {
		ended := violation(rules.EventDetected, rules.EventSent)
		ended.Active = false
		texts, colors := cells(ended)
		Expect(texts[5]).To(Equal("action sent"))
		Expect(colors).To(HaveEach(theme.ColorDim))
	})

	It("offers a filter the rule name and nothing else", func() {
		Expect(render(violation(rules.EventDetected)).Match).To(Equal([]string{"slow"}))
	})

	Describe("a long expression", func() {
		expression := func(s string) string {
			v := violation(rules.EventDetected)
			v.Expression = s
			texts, _ := cells(v)
			return texts[3]
		}

		It("is kept whole up to 60 bytes", func() {
			whole := strings.Repeat("a", 60)
			Expect(expression(whole)).To(Equal(whole))
		})

		It("is cut to 60 bytes, the last three an ellipsis", func() {
			Expect(expression(strings.Repeat("a", 61))).To(Equal(strings.Repeat("a", 57) + "..."))
		})

		// The cut has always counted bytes, so text that would fit by its
		// characters is cut all the same.
		It("is measured in bytes, not characters", func() {
			accented := strings.Repeat("é", 40)
			Expect(expression(accented)).To(Equal(accented[:57] + "..."))
		})
	})
})
