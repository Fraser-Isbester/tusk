package workspace_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/tui/workspace"
)

func TestWorkspace(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Workspace FSM Suite")
}

func hintKeys(hints []workspace.KeyHint) []string {
	keys := make([]string, len(hints))
	for i, h := range hints {
		keys[i] = h.Key
	}
	return keys
}

var _ = Describe("Workspace FSM", func() {
	Describe("DrawerState", func() {
		It("formats canonical string names and validates bounds", func() {
			Expect(workspace.DrawerClosed.String()).To(Equal("closed"))
			Expect(workspace.DrawerSide.String()).To(Equal("side"))
			Expect(workspace.DrawerTakeover.String()).To(Equal("takeover"))
			Expect(workspace.DrawerState(99).String()).To(Equal("unknown"))

			Expect(workspace.DrawerClosed.Valid()).To(BeTrue())
			Expect(workspace.DrawerSide.Valid()).To(BeTrue())
			Expect(workspace.DrawerTakeover.Valid()).To(BeTrue())
			Expect(workspace.DrawerState(99).Valid()).To(BeFalse())
		})
	})

	Describe("NewState and Clone", func() {
		It("strictly disables write capabilities when ReadOnly is true", func() {
			st := workspace.NewState("queries", true, workspace.DefaultCapabilities())
			Expect(st.ActiveView).To(Equal("queries"))
			Expect(st.ReadOnly).To(BeTrue())
			Expect(st.Capabilities.CanCancel).To(BeFalse())
			Expect(st.Capabilities.CanTerminate).To(BeFalse())
			Expect(st.Capabilities.CanEditRules).To(BeFalse())
			Expect(st.Capabilities.CanRunPlugins).To(BeFalse())
			Expect(st.Capabilities.CanExplain).To(BeTrue())
		})

		It("deep-copies ViewStack on Clone", func() {
			st := workspace.NewState("queries", false, workspace.DefaultCapabilities())
			st.ViewStack = []string{"sessions", "locks"}
			cp := st.Clone()
			cp.ViewStack[0] = "mutated"
			Expect(st.ViewStack[0]).To(Equal("sessions"))
		})
	})

	Describe("Reduce", func() {
		var initial workspace.State

		BeforeEach(func() {
			initial = workspace.NewState("queries", false, workspace.DefaultCapabilities())
		})

		It("is a no-op on nil event", func() {
			next, effects := workspace.Reduce(initial, nil)
			Expect(next).To(Equal(initial))
			Expect(effects).To(BeEmpty())
		})

		It("switches views, pushes history, and clears detail and modal", func() {
			s1, _ := workspace.Reduce(initial, workspace.OpenDetailEvent{Page: "query-detail"})
			s2, _ := workspace.Reduce(s1, workspace.OpenModalEvent{Modal: "confirm-kill"})

			s3, effects := workspace.Reduce(s2, workspace.SwitchViewEvent{View: "locks"})
			Expect(s3.ActiveView).To(Equal("locks"))
			Expect(s3.ViewStack).To(Equal([]string{"queries"}))
			Expect(s3.DetailPage).To(BeEmpty())
			Expect(s3.Modal).To(BeEmpty())
			Expect(s3.Revision).To(Equal(s2.Revision + 1))
			Expect(effects).To(Equal([]workspace.Effect{
				workspace.EffectCloseModal{Modal: "confirm-kill"},
				workspace.EffectCloseDetail{Page: "query-detail"},
				workspace.EffectSwitchView{View: "locks"},
			}))

			// Switching to the same view with no detail/modal is a no-op.
			s4, effects := workspace.Reduce(s3, workspace.SwitchViewEvent{View: "locks"})
			Expect(s4).To(Equal(s3))
			Expect(effects).To(BeEmpty())

			// Empty view name is a no-op.
			s5, effects := workspace.Reduce(s3, workspace.SwitchViewEvent{View: ""})
			Expect(s5).To(Equal(s3))
			Expect(effects).To(BeEmpty())
		})

		It("opens and closes detail pages", func() {
			s1, effects := workspace.Reduce(initial, workspace.OpenDetailEvent{Page: "query-detail"})
			Expect(s1.DetailPage).To(Equal("query-detail"))
			Expect(effects).To(Equal([]workspace.Effect{workspace.EffectOpenDetail{Page: "query-detail"}}))

			// Opening the same detail page is a no-op.
			s2, effects := workspace.Reduce(s1, workspace.OpenDetailEvent{Page: "query-detail"})
			Expect(s2).To(Equal(s1))
			Expect(effects).To(BeEmpty())

			s3, effects := workspace.Reduce(s1, workspace.CloseDetailEvent{})
			Expect(s3.DetailPage).To(BeEmpty())
			Expect(effects).To(Equal([]workspace.Effect{workspace.EffectCloseDetail{Page: "query-detail"}}))

			// Closing when already closed is a no-op.
			s4, effects := workspace.Reduce(s3, workspace.CloseDetailEvent{})
			Expect(s4).To(Equal(s3))
			Expect(effects).To(BeEmpty())
		})

		It("opens and closes modals", func() {
			s1, effects := workspace.Reduce(initial, workspace.OpenModalEvent{Modal: "help"})
			Expect(s1.Modal).To(Equal("help"))
			Expect(effects).To(Equal([]workspace.Effect{workspace.EffectOpenModal{Modal: "help"}}))

			s2, effects := workspace.Reduce(s1, workspace.CloseModalEvent{})
			Expect(s2.Modal).To(BeEmpty())
			Expect(effects).To(Equal([]workspace.Effect{workspace.EffectCloseModal{Modal: "help"}}))

			// Closing when already closed is a no-op.
			s3, effects := workspace.Reduce(s2, workspace.CloseModalEvent{})
			Expect(s3).To(Equal(s2))
			Expect(effects).To(BeEmpty())
		})

		It("cycles drawer states on ToggleDrawerEvent and validates SetDrawerEvent", func() {
			s1, eff1 := workspace.Reduce(initial, workspace.ToggleDrawerEvent{})
			Expect(s1.Drawer).To(Equal(workspace.DrawerSide))
			Expect(eff1).To(Equal([]workspace.Effect{workspace.EffectSetDrawer{State: workspace.DrawerSide}}))

			s2, eff2 := workspace.Reduce(s1, workspace.ToggleDrawerEvent{})
			Expect(s2.Drawer).To(Equal(workspace.DrawerTakeover))
			Expect(eff2).To(Equal([]workspace.Effect{workspace.EffectSetDrawer{State: workspace.DrawerTakeover}}))

			s3, eff3 := workspace.Reduce(s2, workspace.ToggleDrawerEvent{})
			Expect(s3.Drawer).To(Equal(workspace.DrawerClosed))
			Expect(eff3).To(Equal([]workspace.Effect{workspace.EffectSetDrawer{State: workspace.DrawerClosed}}))

			// Invalid SetDrawerEvent is a no-op.
			s4, eff4 := workspace.Reduce(s3, workspace.SetDrawerEvent{State: workspace.DrawerState(42)})
			Expect(s4).To(Equal(s3))
			Expect(eff4).To(BeEmpty())

			// Explicit SetDrawerEvent transitions directly.
			s5, eff5 := workspace.Reduce(s3, workspace.SetDrawerEvent{State: workspace.DrawerTakeover})
			Expect(s5.Drawer).To(Equal(workspace.DrawerTakeover))
			Expect(eff5).To(Equal([]workspace.Effect{workspace.EffectSetDrawer{State: workspace.DrawerTakeover}}))
		})

		It("enforces Esc precedence: modal -> detail -> drawer -> view stack", func() {
			s, _ := workspace.Reduce(initial, workspace.SwitchViewEvent{View: "transactions"})
			s, _ = workspace.Reduce(s, workspace.SetDrawerEvent{State: workspace.DrawerSide})
			s, _ = workspace.Reduce(s, workspace.OpenDetailEvent{Page: "txn-detail"})
			s, _ = workspace.Reduce(s, workspace.OpenModalEvent{Modal: "explain-confirm"})

			// 1. Esc closes modal first.
			s, eff := workspace.Reduce(s, workspace.EscEvent{})
			Expect(s.Modal).To(BeEmpty())
			Expect(s.DetailPage).To(Equal("txn-detail"))
			Expect(s.Drawer).To(Equal(workspace.DrawerSide))
			Expect(s.ActiveView).To(Equal("transactions"))
			Expect(eff).To(Equal([]workspace.Effect{workspace.EffectCloseModal{Modal: "explain-confirm"}}))

			// 2. Esc closes detail page second.
			s, eff = workspace.Reduce(s, workspace.EscEvent{})
			Expect(s.DetailPage).To(BeEmpty())
			Expect(s.Drawer).To(Equal(workspace.DrawerSide))
			Expect(s.ActiveView).To(Equal("transactions"))
			Expect(eff).To(Equal([]workspace.Effect{workspace.EffectCloseDetail{Page: "txn-detail"}}))

			// 3. Esc closes drawer third.
			s, eff = workspace.Reduce(s, workspace.EscEvent{})
			Expect(s.Drawer).To(Equal(workspace.DrawerClosed))
			Expect(s.ActiveView).To(Equal("transactions"))
			Expect(eff).To(Equal([]workspace.Effect{workspace.EffectSetDrawer{State: workspace.DrawerClosed}}))

			// 4. Esc pops view stack fourth.
			s, eff = workspace.Reduce(s, workspace.EscEvent{})
			Expect(s.ActiveView).To(Equal("queries"))
			Expect(s.ViewStack).To(BeEmpty())
			Expect(eff).To(Equal([]workspace.Effect{workspace.EffectSwitchView{View: "queries"}}))

			// 5. Esc at root with nothing open is a no-op.
			prev := s
			s, eff = workspace.Reduce(s, workspace.EscEvent{})
			Expect(s).To(Equal(prev))
			Expect(eff).To(BeEmpty())
		})

		It("gates and restores write capabilities on SetReadOnlyEvent and SetCapabilitiesEvent", func() {
			// Enable ReadOnly -> all write capabilities become false.
			s1, eff1 := workspace.Reduce(initial, workspace.SetReadOnlyEvent{ReadOnly: true})
			Expect(s1.ReadOnly).To(BeTrue())
			Expect(s1.Capabilities.CanCancel).To(BeFalse())
			Expect(s1.Capabilities.CanTerminate).To(BeFalse())
			Expect(s1.Capabilities.CanEditRules).To(BeFalse())
			Expect(s1.Capabilities.CanRunPlugins).To(BeFalse())
			Expect(s1.Capabilities.CanExplain).To(BeTrue())
			Expect(eff1).To(Equal([]workspace.Effect{workspace.EffectUpdateCapabilities{
				ReadOnly:     true,
				Capabilities: s1.Capabilities,
			}}))

			// Updating capabilities while ReadOnly still keeps write capabilities false.
			s2, _ := workspace.Reduce(s1, workspace.SetCapabilitiesEvent{
				Capabilities: workspace.Capabilities{
					CanCancel:     true,
					CanTerminate:  true,
					CanExplain:    false,
					CanEditRules:  true,
					CanRunPlugins: true,
				},
			})
			Expect(s2.Capabilities.CanCancel).To(BeFalse())
			Expect(s2.Capabilities.CanTerminate).To(BeFalse())
			Expect(s2.Capabilities.CanEditRules).To(BeFalse())
			Expect(s2.Capabilities.CanRunPlugins).To(BeFalse())
			Expect(s2.Capabilities.CanExplain).To(BeFalse())

			// Disabling ReadOnly restores the latest base capabilities.
			s3, eff3 := workspace.Reduce(s2, workspace.SetReadOnlyEvent{ReadOnly: false})
			Expect(s3.ReadOnly).To(BeFalse())
			Expect(s3.Capabilities.CanCancel).To(BeTrue())
			Expect(s3.Capabilities.CanTerminate).To(BeTrue())
			Expect(s3.Capabilities.CanEditRules).To(BeTrue())
			Expect(s3.Capabilities.CanRunPlugins).To(BeTrue())
			Expect(s3.Capabilities.CanExplain).To(BeFalse())
			Expect(eff3).To(Equal([]workspace.Effect{workspace.EffectUpdateCapabilities{
				ReadOnly:     false,
				Capabilities: s3.Capabilities,
			}}))
		})

		It("never mutates the input State", func() {
			s1, _ := workspace.Reduce(initial, workspace.SwitchViewEvent{View: "locks"})
			snapshot := s1.Clone()

			_, _ = workspace.Reduce(s1, workspace.SwitchViewEvent{View: "sessions"})
			Expect(s1).To(Equal(snapshot))
		})
	})

	Describe("KeyHints", func() {
		It("includes write keys on queries when writable", func() {
			hints := workspace.KeyHints("queries", workspace.DefaultCapabilities())
			Expect(hintKeys(hints)).To(ContainElements("e", "c", "t", "P"))
			Expect(workspace.FormatKeyHints(hints)).To(ContainSubstring("c:cancel"))
			Expect(workspace.FormatKeyHints(hints)).To(ContainSubstring("t:terminate"))
		})

		It("omits write keys on queries when ReadOnly", func() {
			caps := workspace.DefaultCapabilities().Effective(true)
			hints := workspace.KeyHints("queries", caps)
			keys := hintKeys(hints)
			Expect(keys).NotTo(ContainElement("c"))
			Expect(keys).NotTo(ContainElement("t"))
			Expect(keys).NotTo(ContainElement("P"))
			Expect(keys).To(ContainElements("Enter", "y", "e", "/", "p", ":"))
		})

		It("omits rule mutation keys on rules when ReadOnly or CanEditRules is false", func() {
			writable := workspace.KeyHints("rules", workspace.DefaultCapabilities())
			Expect(hintKeys(writable)).To(ContainElements("n", "e", "d"))
			Expect(workspace.FormatKeyHints(writable)).To(ContainSubstring("n:add"))

			ro := workspace.KeyHints("rules", workspace.DefaultCapabilities().Effective(true))
			keys := hintKeys(ro)
			Expect(keys).NotTo(ContainElement("n"))
			Expect(keys).NotTo(ContainElement("e"))
			Expect(keys).NotTo(ContainElement("d"))
			Expect(keys).To(ContainElements("Enter", ":"))
		})

		It("omits terminate key on locks and sessions when CanTerminate is false", func() {
			ro := workspace.DefaultCapabilities().Effective(true)
			Expect(hintKeys(workspace.KeyHints("locks", ro))).NotTo(ContainElement("t"))
			Expect(hintKeys(workspace.KeyHints("sessions", ro))).NotTo(ContainElement("t"))
		})

		It("omits explain key on slow view when CanExplain is false", func() {
			caps := workspace.DefaultCapabilities()
			caps.CanExplain = false
			Expect(hintKeys(workspace.KeyHints("slow", caps))).NotTo(ContainElement("e"))
		})
	})
})
