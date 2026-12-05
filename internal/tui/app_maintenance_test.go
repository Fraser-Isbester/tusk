package tui

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

var _ = Describe("maintenance view in the app", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		a.viewMap["maintenance"].(*views.Maintenance).SetFetch(func(context.Context) (*db.MaintenanceStatus, error) {
			return &db.MaintenanceStatus{Database: "app"}, nil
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
			Expect(a.activeView).To(Equal("maintenance"))
			Expect(a.pages.HasPage("maintenance")).To(BeTrue())
		},
		Entry("maintenance", "maintenance"),
		Entry("vacuum", "vacuum"),
		Entry("bloat", "bloat"),
		Entry("maint", "maint"),
		Entry("prefix", "maintena"),
	)

	It("has a tab after replication", func() {
		bar := a.tabBar.GetText(true)
		Expect(strings.Index(bar, "replication")).To(BeNumerically("<", strings.Index(bar, "maintenance")))
		Expect(strings.Index(bar, "maintenance")).To(BeNumerically("<", strings.Index(bar, "rules")))
	})

	It("puts every pane of the view on its page", func() {
		mv := a.viewMap["maintenance"].(*views.Maintenance)
		Expect(pagePrimitive(mv)).To(BeIdenticalTo(mv.Primitive()))
	})

	It("keeps the maintenance tab lit while a table opened from it is showing", func() {
		a.activeView = "maintenance-table-detail"
		Expect(a.parentView()).To(Equal("maintenance"))
	})

	It("is documented in the help page", func() {
		text := strings.Join(helpLines(), "\n")
		for _, want := range []string{":vacuum", ":maintenance", ":bloat", "Maintenance View", "xmin", "wraparound"} {
			Expect(text).To(ContainSubstring(want))
		}
	})
})
