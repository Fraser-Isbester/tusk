package tui

import (
	"context"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// runCommand types text at the ':' prompt and presses Enter, as a user would.
func runCommand(a *App, text string) {
	GinkgoHelper()
	Expect(press(a, ':')).To(BeNil())
	Expect(a.promptActive).To(BeTrue())
	a.cmdPrompt.SetText(text)
	a.cmdPrompt.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
}

// enter presses Enter on a table, which fires its selected func.
func enter(t *tview.Table) {
	t.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
}

var _ = Describe("slow queries, databases and roles views", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		// No database: give the three views something to fetch from.
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return nil, nil })
		a.viewMap["databases"].(*views.Databases).SetFetch(func(context.Context) ([]db.DatabaseInfo, error) { return nil, nil })
		a.viewMap["roles"].(*views.Roles).SetFetch(func(context.Context) ([]db.RoleInfo, error) { return nil, nil })
		a.viewMap["replication"].(*views.Replication).SetFetch(func(context.Context) (*db.ReplicationStatus, error) { return &db.ReplicationStatus{}, nil })
		a.viewMap["maintenance"].(*views.Maintenance).SetFetch(func(context.Context) (*db.MaintenanceStatus, error) { return &db.MaintenanceStatus{}, nil })
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	DescribeTable("the : prompt opens each view by name and alias",
		func(in, view string) {
			runCommand(a, in)
			Expect(a.activeView).To(Equal(view))
			Expect(a.pages.HasPage(view)).To(BeTrue())
		},
		Entry("slow", "slow", "slow"),
		Entry("slowqueries", "slowqueries", "slow"),
		Entry("statements", "statements", "slow"),
		Entry("pgss", "pgss", "slow"),
		Entry("databases", "databases", "databases"),
		Entry("dbs", "dbs", "databases"),
		Entry("d prefix", "d", "databases"),
		Entry("roles", "roles", "roles"),
		Entry("role", "role", "roles"),
		Entry("ro prefix", "ro", "roles"),
	)

	It("lists the views in the tab bar and cycles through them with the arrow keys", func() {
		bar := a.tabBar.GetText(true)
		for _, n := range []string{"slow", "databases", "roles"} {
			Expect(bar).To(ContainSubstring(n))
		}
		a.switchView("slow")
		for _, want := range []string{"databases", "roles", "replication", "maintenance", "rules"} {
			a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModNone))
			Expect(a.activeView).To(Equal(want))
		}
	})

	It("is documented in the help page", func() {
		text := strings.Join(helpLines(), "\n")
		for _, want := range []string{":slow", ":db", ":roles", "pg_stat_statements"} {
			Expect(text).To(ContainSubstring(want))
		}
	})

	It("opens a statement detail with Enter, keeps the list as its parent, and Esc returns", func() {
		sv := a.viewMap["slow"].(*views.SlowQueries)
		rows := []db.SlowQuery{{QueryID: 1, Query: "SELECT 1 FROM t WHERE a = $1", Database: "app", User: "u", Calls: 2}}
		sv.SetFetch(func(context.Context) ([]db.SlowQuery, error) { return rows, nil })
		a.switchView("slow")
		sv.Load(rows)
		sv.Table().Select(1, 0)

		enter(sv.Table())
		Expect(a.activeView).To(Equal("slow-detail"))
		Expect(a.parentView()).To(Equal("slow"))
		Expect(a.tabBar.GetText(true)).To(ContainSubstring("slow(1)"))

		a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		Expect(a.activeView).To(Equal("slow"))
		Expect(a.pages.HasPage("slow-detail")).To(BeFalse())
	})

	It("does nothing on Enter when the slow view has no rows (missing extension)", func() {
		a.switchView("slow")
		sv := a.viewMap["slow"].(*views.SlowQueries)
		enter(sv.Table())
		Expect(a.activeView).To(Equal("slow"))
	})

	It("opens the queries view filtered to the selected database or role", func() {
		dv := a.viewMap["databases"].(*views.Databases)
		dbRows := []db.DatabaseInfo{{Name: "billing", Size: 1, Owner: "o"}}
		dv.SetFetch(func(context.Context) ([]db.DatabaseInfo, error) { return dbRows, nil })
		a.switchView("databases")
		dv.Load(dbRows)
		dv.Table().Select(1, 0)
		enter(dv.Table())
		Expect(a.activeView).To(Equal("queries"))
		Expect(a.filterText).To(Equal("billing"))

		rv := a.viewMap["roles"].(*views.Roles)
		roleRows := []db.RoleInfo{{Name: "alice", ConnLimit: -1}}
		rv.SetFetch(func(context.Context) ([]db.RoleInfo, error) { return roleRows, nil })
		a.switchView("roles")
		rv.Load(roleRows)
		rv.Table().Select(1, 0)
		enter(rv.Table())
		Expect(a.activeView).To(Equal("queries"))
		Expect(a.filterText).To(Equal("alice"))
	})
})
