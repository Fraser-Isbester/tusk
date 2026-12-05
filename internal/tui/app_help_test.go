package tui

import (
	"strings"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("help key", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	It("advertises ? and no longer h", func() {
		Expect(statusText(a)).To(ContainSubstring("<?>help"))
		Expect(statusText(a)).NotTo(ContainSubstring("<h>help"))
	})

	DescribeTable("opens and closes",
		func(open, closeKey rune) {
			Expect(press(a, open)).To(BeNil())
			Expect(a.activeView).To(Equal(helpPage))
			Expect(a.pages.HasPage(helpPage)).To(BeTrue())

			Expect(press(a, closeKey)).To(BeNil())
			Expect(a.activeView).To(Equal("queries"))
			Expect(a.pages.HasPage(helpPage)).To(BeFalse())
			Expect(a.viewStack).To(BeEmpty())
		},
		Entry("? then ?", '?', '?'),
		Entry("h then h", 'h', 'h'),
		Entry("? then h", '?', 'h'),
		Entry("h then ?", 'h', '?'),
	)

	It("closes on Esc", func() {
		press(a, '?')
		a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		Expect(a.activeView).To(Equal("queries"))
		Expect(a.pages.HasPage(helpPage)).To(BeFalse())
	})

	It("documents pause, refresh and help", func() {
		text := strings.Join(helpLines(), "\n")
		Expect(text).To(ContainSubstring("Pause / resume"))
		Expect(text).To(ContainSubstring("Refresh once"))
		Expect(text).To(ContainSubstring("This help"))
		Expect(text).To(ContainSubstring("Esc, ? or h to close"))
	})
})
