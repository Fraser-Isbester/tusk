package tui

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// stoppableDetail stands in for a detail page with a background refresh.
type stoppableDetail struct {
	*tview.Box
	stops int
}

func (d *stoppableDetail) Stop() { d.stops++ }

// spyView counts Stop calls on a real list view.
type spyView struct {
	View
	stops int
}

func (s *spyView) Stop() { s.stops++; s.View.Stop() }

var _ = Describe("App detail page lifecycle", func() {
	var (
		a       *App
		detail  *stoppableDetail
		queries *spyView
	)

	BeforeEach(func() {
		// No database or terminal is needed: views only touch the poller once
		// a snapshot arrives, and the poller is never run here.
		a = NewApp(nil, nil, "test", "", "tester", false, nil)
		queries = &spyView{View: a.viewMap["queries"]}
		a.viewMap["queries"] = queries
		DeferCleanup(func() { queries.View.Stop() })

		detail = &stoppableDetail{Box: tview.NewBox()}
		a.showDetail("query-detail", detail)
		Expect(a.pages.HasPage("query-detail")).To(BeTrue())
		Expect(a.activeView).To(Equal("query-detail"))
	})

	It("stops the detail and the list underneath when jumping to another view", func() {
		stopsBefore := queries.stops
		a.switchView("transactions")

		Expect(detail.stops).To(Equal(1))
		Expect(a.pages.HasPage("query-detail")).To(BeFalse())
		Expect(queries.stops).To(BeNumerically(">", stopsBefore))
		Expect(a.activeView).To(Equal("transactions"))
		for _, name := range a.viewStack {
			Expect(a.viewMap).To(HaveKey(name), "no stale detail pages on the stack")
		}
		Expect(a.detailStops).To(BeEmpty())
	})

	It("stops and removes the detail on Esc and returns to the list", func() {
		evt := a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))

		Expect(evt).To(BeNil())
		Expect(detail.stops).To(Equal(1))
		Expect(a.pages.HasPage("query-detail")).To(BeFalse())
		Expect(a.activeView).To(Equal("queries"))
		Expect(a.detailStops).To(BeEmpty())
	})

	It("still closes the detail on Esc while a text field in it has focus", func() {
		a.app.SetFocus(tview.NewInputField())
		evt := a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))

		Expect(evt).To(BeNil())
		Expect(a.pages.HasPage("query-detail")).To(BeFalse())
		Expect(a.activeView).To(Equal("queries"))
	})

	It("stops a detail page that is replaced by one with the same name", func() {
		replacement := &stoppableDetail{Box: tview.NewBox()}
		a.showDetail("query-detail", replacement)

		Expect(detail.stops).To(Equal(1))
		Expect(replacement.stops).To(BeZero())
	})

	It("stops every open detail page, including nested ones", func() {
		nested := &stoppableDetail{Box: tview.NewBox()}
		a.showDetail("txn-detail", nested)

		a.switchView("locks")

		Expect(detail.stops).To(Equal(1))
		Expect(nested.stops).To(Equal(1))
		Expect(a.pages.HasPage("txn-detail")).To(BeFalse())
	})
})
