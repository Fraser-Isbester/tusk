package view

import (
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// pressAndSettle presses a key, then Ctrl-E as a marker, and reports whether
// the UI goroutine got as far as the marker within a few seconds. Keys are
// handled in order, so a handler stuck in a loop on the first key never gets
// to the marker.
func (w *demoWorld) pressAndSettle(key tcell.Key, r rune) bool {
	var before bool
	w.onUI(func() { before = w.a.headerExpanded })
	w.screen.InjectKey(key, r, tcell.ModNone)
	w.screen.InjectKey(tcell.KeyCtrlE, 0, tcell.ModCtrl)

	deadline := time.After(3 * time.Second)
	for {
		toggled := make(chan bool, 1)
		go func() { w.a.app.QueueUpdate(func() { toggled <- w.a.headerExpanded != before }) }()
		select {
		case ok := <-toggled:
			if ok {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		case <-deadline:
			return false
		}
	}
}

func (w *demoWorld) typeText(s string) {
	for _, r := range s {
		w.screen.InjectKey(tcell.KeyRune, r, tcell.ModNone)
	}
}

var _ = Describe("movement keys on a list with nothing to select", func() {
	var w *demoWorld

	BeforeEach(func() { w = newDemoWorld() })
	AfterEach(func() { w.stop() })

	DescribeTable("a filter that matches nothing, then j or k, leaves the TUI responsive",
		func(view, marker string, key rune) {
			w.onUI(func() { w.a.switchView(view) })
			Eventually(w.text, 5*time.Second).Should(ContainSubstring(marker))

			w.typeText("/zzzz")
			w.screen.InjectKey(tcell.KeyEnter, 0, tcell.ModNone)
			Eventually(func() (s string) {
				w.onUI(func() { s = w.a.filterText })
				return s
			}).Should(Equal("zzzz"))

			Eventually(w.text).ShouldNot(ContainSubstring(marker))
			Expect(w.pressAndSettle(tcell.KeyRune, key)).To(BeTrue(), "the UI goroutine stopped responding")
		},
		Entry("queries j", "queries", "metabase", 'j'),
		Entry("queries k", "queries", "metabase", 'k'),
		Entry("transactions", "transactions", "billing-worker", 'j'),
		Entry("sessions", "sessions", "metabase", 'j'),
		Entry("tables", "tables", "order_items", 'j'),
		Entry("locks", "locks", "4302", 'j'),
		Entry("blocking", "blocking", "4301", 'j'),
		Entry("indexes", "indexes", "accounts_pkey", 'j'),
		Entry("slow", "slow", "customers", 'j'),
		Entry("databases", "databases", "analytics", 'j'),
		Entry("roles", "roles", "replicator", 'j'),
		Entry("replication", "replication", "standby-east", 'j'),
		Entry("maintenance", "maintenance", "scanning heap", 'j'),
	)

	// Detail panes and pickers are tables too: whichever table has the focus,
	// a selection left past the end of a header-only table must not loop.
	DescribeTable("any focused table, whatever the movement key",
		func(key tcell.Key, r rune) {
			w.onUI(func() {
				t := tview.NewTable().SetSelectable(true, false)
				t.SetCell(0, 0, tview.NewTableCell("HEADER").SetSelectable(false))
				t.SetCell(0, 1, tview.NewTableCell("OTHER").SetSelectable(false))
				t.Select(3, 0)
				w.a.pages.AddAndSwitchToPage("empty-table", t, true)
				w.a.app.SetFocus(t)
			})
			Expect(w.pressAndSettle(key, r)).To(BeTrue(), "the UI goroutine stopped responding")
		},
		Entry("j", tcell.KeyRune, 'j'),
		Entry("k", tcell.KeyRune, 'k'),
		Entry("Down", tcell.KeyDown, rune(0)),
		Entry("Up", tcell.KeyUp, rune(0)),
		Entry("PgDn", tcell.KeyPgDn, rune(0)),
		Entry("PgUp", tcell.KeyPgUp, rune(0)),
		Entry("Ctrl-F", tcell.KeyCtrlF, rune(0)),
		Entry("Ctrl-B", tcell.KeyCtrlB, rune(0)),
	)

	It("still moves the selection on a table with rows", func() {
		var t *tview.Table
		w.onUI(func() {
			t = tview.NewTable().SetSelectable(true, false)
			t.SetCell(0, 0, tview.NewTableCell("HEADER").SetSelectable(false))
			t.SetCell(1, 0, tview.NewTableCell("one"))
			t.SetCell(2, 0, tview.NewTableCell("two"))
			t.Select(1, 0)
			w.a.pages.AddAndSwitchToPage("rows-table", t, true)
			w.a.app.SetFocus(t)
		})
		Expect(w.pressAndSettle(tcell.KeyRune, 'j')).To(BeTrue())
		w.onUI(func() {
			row, _ := t.GetSelection()
			Expect(row).To(Equal(2))
		})
	})
})
