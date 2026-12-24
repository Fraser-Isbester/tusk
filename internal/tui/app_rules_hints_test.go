package tui

import (
	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/tui/workspace"
)

var _ = Describe("the rules view's key hints", func() {
	var w *demoWorld

	BeforeEach(func() { w = newDemoWorld() })
	AfterEach(func() { w.stop() })

	It("name the keys the rules view handles", func() {
		var (
			header  string
			canEdit bool
			addKey  string
			handled bool
		)
		w.onUI(func() {
			w.a.switchView("rules")
			header = w.a.header.GetText(true)
			_, caps := w.a.hintContext()
			canEdit = caps.CanEditRules
			for _, h := range workspace.KeyHints("rules", caps) {
				if h.Label == "add" && len(h.Key) == 1 {
					addKey = h.Key
					evt := tcell.NewEventKey(tcell.KeyRune, rune(h.Key[0]), tcell.ModNone)
					handled = w.a.viewMap["rules"].Table().GetInputCapture()(evt) == nil
				}
			}
		})
		Expect(canEdit).To(BeTrue())
		Expect(header).To(ContainSubstring("n add"))
		Expect(header).NotTo(ContainSubstring("a add"))
		Expect(addKey).To(Equal("n"))
		Expect(handled).To(BeTrue(), "the rules view does not handle the add hint's key")
	})
})
