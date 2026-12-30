package render

import (
	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ Renderer[client.IndexInfo] = Indexes{}

var _ = Describe("Indexes", func() {
	// rowOf renders one index as a paint does.
	rowOf := func(idx client.IndexInfo) model1.Row {
		GinkgoHelper()
		var row model1.Row
		Expect(Indexes{}.Render(idx, &row)).To(BeTrue(), "every index is shown")
		return row
	}
	texts := func(row model1.Row) []string {
		out := make([]string, len(row.Cells))
		for i, c := range row.Cells {
			out[i] = c.Text
		}
		return out
	}

	It("has the columns TABLE, INDEX, SCANS and SIZE, with INDEX taking the spare width", func() {
		Expect(Indexes{}.Header()).To(Equal(model1.Header{
			{Name: "TABLE"}, {Name: "INDEX", Expand: true}, {Name: "SCANS"}, {Name: "SIZE"},
		}))
	})

	It("draws the table, the index name, the scan count and the size", func() {
		row := rowOf(client.IndexInfo{
			Schema: "public", Table: "orders", IndexName: "orders_pkey",
			Scans: 1234, TupRead: 98765, TupFetch: 4321, Size: 2 << 20,
		})

		Expect(texts(row)).To(Equal([]string{"orders", "orders_pkey", "1234", "2.0 MB"}))
	})

	DescribeTable("colors the whole row by how much the index is used",
		func(scans int64, want tcell.Color) {
			row := rowOf(client.IndexInfo{Table: "orders", IndexName: "orders_created_idx", Scans: scans, Size: 8192})

			Expect(row.Cells).To(HaveLen(4))
			for _, c := range row.Cells {
				Expect(c.Color).To(Equal(want), c.Text)
				Expect(c.Attrs).To(BeZero(), c.Text)
			}
		},
		Entry("never scanned is red", int64(0), theme.ColorRed),
		Entry("scanned once is yellow", int64(1), theme.ColorYellow),
		Entry("99 scans is still yellow", int64(99), theme.ColorYellow),
		Entry("100 scans is an index in use", int64(100), theme.ColorFg),
		Entry("a busy index", int64(5_000_000), theme.ColorFg),
	)

	It("draws names as they are, without escaping what looks like a color tag", func() {
		row := rowOf(client.IndexInfo{Table: "t[red]", IndexName: "idx[b]"})

		Expect(texts(row)[:2]).To(Equal([]string{"t[red]", "idx[b]"}))
	})

	It("gives a row no identity and no match values: the cursor keeps its row number and a filter reads the cells", func() {
		row := rowOf(client.IndexInfo{Schema: "audit", Table: "orders", IndexName: "orders_pkey", Scans: 7})

		Expect(row.ID).To(BeNil())
		Expect(row.Match).To(BeNil())
		Expect(texts(row)).NotTo(ContainElement("audit"), "the schema is not shown, so it is not searched")
	})

	It("neither sorts nor keeps rows that ended", func() {
		var r any = Indexes{}
		_, sorts := r.(Sorter[client.IndexInfo])
		_, keeps := r.(HistoryRenderer[client.IndexInfo])

		Expect(sorts).To(BeFalse())
		Expect(keeps).To(BeFalse())
	})
})
