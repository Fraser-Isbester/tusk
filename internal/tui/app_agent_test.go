package tui

import (
	"github.com/gdamore/tcell/v2"

	"github.com/fraser-isbester/tusk/internal/agent"
	"github.com/fraser-isbester/tusk/internal/tui/workspace"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("agent drawer (Ctrl-Y)", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", ""), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	It("cycles Closed -> Side -> Takeover -> Closed on Ctrl-Y", func() {
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerClosed))
		Expect(a.agentDrawer).NotTo(BeNil())

		ctrlY := tcell.NewEventKey(tcell.KeyCtrlY, 0, tcell.ModCtrl)
		Expect(a.app.GetInputCapture()(ctrlY)).To(BeNil())
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerSide))

		Expect(a.app.GetInputCapture()(ctrlY)).To(BeNil())
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerTakeover))

		Expect(a.app.GetInputCapture()(ctrlY)).To(BeNil())
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerClosed))
	})

	It("closes the drawer on Esc", func() {
		ctrlY := tcell.NewEventKey(tcell.KeyCtrlY, 0, tcell.ModCtrl)
		esc := tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone)

		Expect(a.app.GetInputCapture()(ctrlY)).To(BeNil())
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerSide))

		Expect(a.app.GetInputCapture()(esc)).To(BeNil())
		Expect(a.ws.Drawer).To(Equal(workspace.DrawerClosed))
	})

	It("respects ReadOnly on the agent drawer and status bar", func() {
		sess := testSession("prod-ro", "")
		sess.Readonly = true
		roApp := NewApp(sess, nil)
		DeferCleanup(func() {
			for _, v := range roApp.viewMap {
				v.Stop()
			}
		})

		Expect(roApp.ws.ReadOnly).To(BeTrue())
		Expect(roApp.agentDrawer.ReadOnly()).To(BeTrue())
		Expect(roApp.agentDrawer.Session().Mode()).To(Equal(agent.ModeSafety))
		Expect(statusText(roApp)).To(ContainSubstring("[RO]"))
		Expect(statusText(roApp)).NotTo(ContainSubstring("<c>cancel"))
		Expect(statusText(roApp)).NotTo(ContainSubstring("<t>terminate"))
	})
})
