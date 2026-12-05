package views

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("NewRuleForm", func() {
	// formOf digs the tview.Form out of the centered modal NewRuleForm returns.
	formOf := func(p tview.Primitive) *tview.Form {
		GinkgoHelper()
		modal := p.(*tview.Flex)
		row := modal.GetItem(1).(*tview.Flex)
		inner := row.GetItem(1).(*tview.Flex)
		return inner.GetItem(0).(*tview.Form)
	}
	press := func(b *tview.Button) {
		b.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
	}

	It("keeps an existing rule's notify list when it is edited and saved", func() {
		existing := &rules.RuleConfig{
			Name: "kill-idle", Resource: "transaction", When: "state == 'idle in transaction'",
			Action: "terminate", Notify: []string{"oncall", "events"},
		}
		var saved *rules.RuleConfig
		form := formOf(NewRuleForm(nil, false, existing, func(c rules.RuleConfig) { saved = &c }, func() {}))
		form.GetFormItemByLabel("Cooldown").(*tview.InputField).SetText("5m")
		press(form.GetButton(form.GetButtonIndex("Save")))

		Expect(saved).NotTo(BeNil(), "the form should have validated and saved")
		Expect(saved.Cooldown).To(Equal("5m"))
		Expect(saved.Notify).To(Equal([]string{"oncall", "events"}))
	})

	It("leaves notify empty for a new rule", func() {
		var saved *rules.RuleConfig
		form := formOf(NewRuleForm(nil, false, nil, func(c rules.RuleConfig) { saved = &c }, func() {}))
		form.GetFormItemByLabel("Name").(*tview.InputField).SetText("n")
		form.GetFormItemByLabel("When").(*tview.InputField).SetText("duration > duration('1s')")
		press(form.GetButton(form.GetButtonIndex("Save")))
		Expect(saved).NotTo(BeNil())
		Expect(saved.Notify).To(BeEmpty())
	})
})
