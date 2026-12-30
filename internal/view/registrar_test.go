package view

import (
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/view/cmd"
)

var _ = Describe("the command registry", func() {
	It("maps every command to a view the app registers", func() {
		// A typo in a ViewName silently breaks :command navigation.
		a := &App{app: tview.NewApplication(), viewMap: map[string]View{}, queryHistory: client.NewQueryHistory(1), db: &clienttest.Fake{}}
		a.buildLayout()
		a.registerViews() // constructors only; nothing is started or queried
		for _, c := range cmd.NewRegistry().Commands() {
			Expect(a.viewMap).To(HaveKey(c.ViewName), c.Name)
		}
	})
})

var _ = Describe("the view registrar", func() {
	var a *App

	BeforeEach(func() {
		// No session: the constructors run, nothing is started or queried.
		a = &App{app: tview.NewApplication(), viewMap: map[string]View{}, queryHistory: client.NewQueryHistory(1), db: &clienttest.Fake{}}
		a.buildLayout()
	})

	It("has an entry for every tab and a tab for every entry", func() {
		entries := viewers()
		names := make([]string, len(entries))
		for i, vw := range entries {
			names[i] = vw.name
		}
		Expect(names).To(ConsistOf(a.viewOrder))
	})

	It("registers every entry under its name, on a hidden page of that name", func() {
		a.registerViews()
		Expect(a.viewMap).To(HaveLen(len(viewers())))
		for _, vw := range viewers() {
			Expect(a.viewMap).To(HaveKey(vw.name))
			Expect(a.pages.GetPage(vw.name)).To(BeIdenticalTo(pagePrimitive(a.viewMap[vw.name])), vw.name)
		}
		front, _ := a.pages.GetFrontPage()
		Expect(front).To(BeEmpty(), "switchView shows a page, not registration")
	})

	It("wires nothing, and does not fail, for a view that is missing", func() {
		Expect(a.wireNavigation).NotTo(Panic())
	})

	It("wires nothing, and does not fail, for a view of another type", func() {
		a.registerViews()
		for name, v := range a.viewMap {
			a.viewMap[name] = &spyView{View: v}
		}
		Expect(a.wireNavigation).NotTo(Panic())
	})
})

// selectedBy adapts a view's own accessor for the name on its selected row.
func selectedBy[V View](name func(V) (string, bool)) func(View) (string, bool) {
	return func(v View) (string, bool) {
		tv, ok := v.(V)
		if !ok {
			return "", false
		}
		return name(tv)
	}
}

// Enter is wired per view by the registrar, and a wiring that does not match
// its view is skipped without a word. So every one of them is pressed here,
// over the simulated server, which has rows for each list.
var _ = Describe("Enter on a list", func() {
	var w *demoWorld

	BeforeEach(func() { w = newDemoWorld() })
	AfterEach(func() {
		w.stop()
		// Quitting ends the session, not the views: the list a spec ended on
		// would go on polling the simulation behind the specs that follow.
		for _, v := range w.a.viewMap {
			v.Stop()
		}
	})

	// enterFirstRow opens a view, waits for it to have a row, puts the cursor
	// on the first one and presses Enter. It returns the page the App is on
	// afterwards and its filter text. before, when not nil, sees the view with
	// the cursor placed.
	//
	// Finding the row and pressing Enter are one step on the UI goroutine, so
	// no refresh comes in between. The screen is not consulted: until the next
	// draw it still shows the list before this one.
	enterFirstRow := func(view string, before func(v View)) (active, filter string) {
		GinkgoHelper()
		var registered bool
		w.onUI(func() {
			if _, registered = w.a.viewMap[view]; registered {
				w.a.switchView(view)
			}
		})
		Expect(registered).To(BeTrue(), "the App registered no such view")
		Eventually(func() (pressed bool) {
			w.onUI(func() {
				v := w.a.viewMap[view]
				t := v.Table()
				if t.GetRowCount() < 2 || t.GetCell(1, 0).NotSelectable {
					return // nothing fetched yet, or a note in place of rows
				}
				t.Select(1, 0)
				if before != nil {
					before(v)
				}
				enter(t)
				active, filter = w.a.activeView, w.a.filterText
				pressed = true
			})
			return pressed
		}, 20*time.Second).Should(BeTrue(), "the list never had a row")
		return active, filter
	}

	DescribeTable("opens the page of the selected row",
		func(view, page string) {
			active, _ := enterFirstRow(view, nil)
			Expect(active).To(MatchRegexp("^" + page + "$"))
		},
		Entry("queries", "queries", "query-detail"),
		Entry("transactions", "transactions", "txn-detail"),
		Entry("tables", "tables", "table-detail"),
		Entry("locks", "locks", "lock-detail"),
		Entry("blocking, on a root that holds a transaction", "blocking", "txn-detail"),
		Entry("slow", "slow", "slow-detail"),
		Entry("maintenance, on a table", "maintenance", "maintenance-table-detail"),
		// Whichever dry-run rule fired last: the page is the one for its resource.
		Entry("violations", "violations", "violation-(query|txn|lock)-detail"),
	)

	DescribeTable("goes to another list, filtered to what the selected row names",
		func(view, target string, selected func(View) (string, bool)) {
			var (
				name string
				ok   bool
			)
			active, filter := enterFirstRow(view, func(v View) { name, ok = selected(v) })
			Expect(ok).To(BeTrue(), "the selected row names nothing")
			Expect(active).To(Equal(target))
			Expect(filter).To(Equal(name))
		},
		Entry("sessions: that user's queries", "sessions", "queries", selectedBy((*Connections).SelectedUser)),
		Entry("databases: that database's queries", "databases", "queries", selectedBy((*Databases).SelectedDatabase)),
		Entry("roles: that role's queries", "roles", "queries", selectedBy((*Roles).SelectedRole)),
		Entry("rules: that rule's violations", "rules", "violations", selectedBy((*Rules).SelectedRule)),
	)

	DescribeTable("opens nothing where a row has no page of its own",
		func(view string) {
			active, _ := enterFirstRow(view, nil)
			Expect(active).To(Equal(view))
		},
		Entry("indexes", "indexes"),
		Entry("replication", "replication"),
	)
})

var _ = Describe("the rules view's key capture", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", ""), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	rulesKey := func(key tcell.Key, r rune) *tcell.EventKey {
		return a.viewMap["rules"].Table().GetInputCapture()(tcell.NewEventKey(key, r, tcell.ModNone))
	}

	DescribeTable("takes the keys that manage rules, even with no rule to act on",
		func(r rune) { Expect(rulesKey(tcell.KeyRune, r)).To(BeNil()) },
		Entry("n: new", 'n'),
		Entry("e: edit", 'e'),
		Entry("d: delete", 'd'),
		Entry("space: toggle", ' '),
	)

	It("leaves every other key to the table and the app", func() {
		Expect(rulesKey(tcell.KeyRune, 'x')).NotTo(BeNil())
		Expect(rulesKey(tcell.KeyEnter, 0)).NotTo(BeNil())
	})
})
