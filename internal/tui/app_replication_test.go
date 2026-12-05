package tui

import (
	"context"
	"strings"

	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

var _ = Describe("replication view in the app", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		a.viewMap["replication"].(*views.Replication).SetFetch(func(context.Context) (*db.ReplicationStatus, error) {
			return &db.ReplicationStatus{}, nil
		})
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	DescribeTable("the : prompt opens it by name and alias",
		func(in string) {
			runCommand(a, in)
			Expect(a.activeView).To(Equal("replication"))
			Expect(a.pages.HasPage("replication")).To(BeTrue())
		},
		Entry("replication", "replication"),
		Entry("repl", "repl"),
		Entry("wal", "wal"),
		Entry("prefix", "repli"),
	)

	It("has a tab between roles and rules", func() {
		bar := a.tabBar.GetText(true)
		Expect(bar).To(ContainSubstring("replication"))
		Expect(strings.Index(bar, "roles")).To(BeNumerically("<", strings.Index(bar, "replication")))
		Expect(strings.Index(bar, "replication")).To(BeNumerically("<", strings.Index(bar, "rules")))
	})

	It("is documented in the help page", func() {
		text := strings.Join(helpLines(), "\n")
		for _, want := range []string{":repl", ":replication", ":wal", "Replication View", "retained WAL"} {
			Expect(text).To(ContainSubstring(want))
		}
	})

	It("puts every pane of the view on its page", func() {
		rv := a.viewMap["replication"].(*views.Replication)
		Expect(pagePrimitive(rv)).To(BeIdenticalTo(rv.Primitive()))
		Expect(pagePrimitive(rv)).NotTo(BeIdenticalTo(tview.Primitive(rv.Table())))
		Expect(pagePrimitive(a.viewMap["databases"])).To(BeIdenticalTo(tview.Primitive(a.viewMap["databases"].Table())), "a single-table view still puts its table on the page")
	})
})
