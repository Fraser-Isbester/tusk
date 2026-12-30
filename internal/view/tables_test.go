package view

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
)

var _ = Describe("the tables view under a filter", func() {
	var v *Tables

	BeforeEach(func() {
		v = NewTablesView(&clienttest.Fake{}, nil)
		v.fetch = func(context.Context) ([]client.TableInfo, error) {
			return []client.TableInfo{{Schema: "public", Name: "accounts"}, {Schema: "public", Name: "orders"}}, nil
		}
		v.refresh()
	})

	// Enter opens SelectedTable. It used to index the full list with the row
	// number, so under a filter it opened a table other than the one shown.
	It("selects the table the row under the cursor shows", func() {
		v.SetFilter("orders")
		v.table.Select(1, 0)

		got, ok := v.SelectedTable()
		Expect(ok).To(BeTrue())
		Expect(got.Name).To(Equal("orders"))
	})

	It("selects nothing when the filter leaves no rows", func() {
		v.SetFilter("no such table")
		v.table.Select(1, 0)

		_, ok := v.SelectedTable()
		Expect(ok).To(BeFalse())
	})
})
