package ui

import (
	"fmt"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// session is a row identity that is not a string, as most views' are.
type session struct{ pid, start int }

// ids lists row identities, top to bottom.
func ids(v ...any) []any { return v }

// identified returns one row per identity. A row's only cell says which
// identity it has.
func identified(ids []any) []model1.Row {
	rows := make([]model1.Row, len(ids))
	for i, id := range ids {
		rows[i].ID = id
		rows[i].Add(theme.ColorFg, fmt.Sprintf("%v", id))
	}
	return rows
}

// texts returns the text of every cell in one row of t.
func texts(t *Table, row int) []string {
	out := make([]string, t.GetColumnCount())
	for col := range out {
		out[col] = t.GetCell(row, col).Text
	}
	return out
}

// expansions returns how far every cell in one row of t expands.
func expansions(t *Table, row int) []int {
	out := make([]int, t.GetColumnCount())
	for col := range out {
		out[col] = t.GetCell(row, col).Expansion
	}
	return out
}

// cursor returns the row the cursor is on. Row 0 is the header.
func cursor(t *Table) int {
	row, _ := t.GetSelection()
	return row
}

var _ = Describe("Table", func() {
	var t *Table
	header := model1.Columns("PID", "*APP", "STATE")
	sessions := []model1.Row{
		{Cells: []model1.Cell{
			{Text: "4301", Color: theme.ColorFg},
			{Text: "pgbench", Color: theme.ColorFg},
			{Text: "idle in transaction", Color: theme.ColorRed, Attrs: tcell.AttrBold},
		}},
		{Cells: []model1.Cell{
			{Text: "4302", Color: theme.ColorYellow},
			{Text: "psql", Color: theme.ColorYellow},
			{Text: "active", Color: theme.ColorYellow},
		}},
	}

	BeforeEach(func() { t = NewTable(RestoreIndex) })

	It("starts empty, with rows to select and the plain border", func() {
		rows, columns := t.GetSelectable()

		Expect(t.GetRowCount()).To(BeZero())
		Expect(rows).To(BeTrue())
		Expect(columns).To(BeFalse())
		Expect(t.GetTitle()).To(BeEmpty())
		Expect(t.GetBorderColor()).To(Equal(theme.ColorBorder))
	})

	It("has a border, and a column of padding between it and the cells", func() {
		t.SetRect(0, 0, 40, 10)

		x, y, width, height := t.GetInnerRect()

		Expect([]int{x, y, width, height}).To(Equal([]int{2, 1, 36, 8}))
	})

	It("takes the terminal's own background", func() {
		Expect(t.GetBackgroundColor()).To(Equal(tcell.ColorDefault))
	})

	It("keeps the header in view while the rows scroll under it", func() {
		t.Update(&model1.TableData{
			Header: header,
			Rows:   identified(ids("row-1", "row-2", "row-3", "row-4", "row-5", "row-6")),
		})
		t.Select(6, 0)

		screen := painted(t.Table, 40, 5) // room for the header and two rows

		Expect(lineOf(screen, 1)).To(HavePrefix("│ PID "))
		Expect(lineOf(screen, 2)).To(HavePrefix("│ row-5 "))
		Expect(lineOf(screen, 3)).To(HavePrefix("│ row-6 "))
	})

	It("draws the row under the cursor in the selection style", func() {
		t.Update(&model1.TableData{Header: header, Rows: identified(ids("row-1", "row-2"))})
		t.Select(2, 0)

		screen := painted(t.Table, 40, 5)

		_, above, _ := screen.Get(2, 2)
		_, under, _ := screen.Get(2, 3)
		Expect(under).To(Equal(theme.SelectedStyle))
		Expect(above).NotTo(Equal(theme.SelectedStyle))
	})

	Describe("the header", func() {
		It("is one cell per column: bold, in the header color, and not for the cursor", func() {
			t.Update(&model1.TableData{Header: header})

			Expect(t.GetRowCount()).To(Equal(1))
			Expect(texts(t, 0)).To(Equal([]string{"PID", "APP", "STATE"}))
			for col := range header {
				cell := t.GetCell(0, col)
				color, attrs := cellStyle(cell)
				Expect(color).To(Equal(theme.ColorTableHeader), cell.Text)
				Expect(attrs).To(Equal(tcell.AttrBold), cell.Text)
				Expect(cell.NotSelectable).To(BeTrue(), cell.Text)
			}
		})

		It("gives a column that expands the spare width", func() {
			t.Update(&model1.TableData{Header: header})

			Expect(expansions(t, 0)).To(Equal([]int{0, 1, 0}))
		})

		DescribeTable("marks the column the table is ordered by",
			func(sort model1.SortColumn, want []string) {
				t.Update(&model1.TableData{Header: header, Sort: sort})

				Expect(texts(t, 0)).To(Equal(want))
				Expect(expansions(t, 0)).To(Equal([]int{0, 1, 0}))
			},
			Entry("with ▲ when ascending", model1.SortColumn{Name: "APP", Asc: true}, []string{"PID", "APP ▲", "STATE"}),
			Entry("with ▼ when descending", model1.SortColumn{Name: "STATE"}, []string{"PID", "APP", "STATE ▼"}),
			Entry("with nothing when the rows are in the order they arrived", model1.SortColumn{}, []string{"PID", "APP", "STATE"}),
			Entry("with nothing when the order is by a column that is not shown", model1.SortColumn{Name: "WAIT", Asc: true}, []string{"PID", "APP", "STATE"}),
		)

		It("marks no column of a table in the order its rows arrived, an unnamed one included", func() {
			t.Update(&model1.TableData{Header: model1.Columns("", "NAME")})

			Expect(texts(t, 0)).To(Equal([]string{"", "NAME"}))
		})
	})

	Describe("the rows", func() {
		BeforeEach(func() {
			t.Update(&model1.TableData{Header: header, Rows: sessions})
		})

		It("are drawn under the header, cell for cell", func() {
			Expect(t.GetRowCount()).To(Equal(3))
			Expect(texts(t, 1)).To(Equal([]string{"4301", "pgbench", "idle in transaction"}))
			Expect(texts(t, 2)).To(Equal([]string{"4302", "psql", "active"}))
		})

		It("have each cell in its own color and attributes", func() {
			for row, want := range sessions {
				for col, c := range want.Cells {
					color, attrs := cellStyle(t.GetCell(row+1, col))
					Expect(color).To(Equal(c.Color), c.Text)
					Expect(attrs).To(Equal(c.Attrs), c.Text)
				}
			}
		})

		It("expand where their column does", func() {
			Expect(expansions(t, 1)).To(Equal([]int{0, 1, 0}))
			Expect(expansions(t, 2)).To(Equal([]int{0, 1, 0}))
		})

		It("are for the cursor", func() {
			for row := 1; row <= len(sessions); row++ {
				for col := range header {
					Expect(t.GetCell(row, col).NotSelectable).To(BeFalse())
				}
			}
		})
	})

	It("draws a row that has more cells than the header has columns", func() {
		wide := model1.Row{}
		wide.Add(theme.ColorFg, "4301", "pgbench")

		t.Update(&model1.TableData{Header: model1.Columns("*PID"), Rows: []model1.Row{wide}})

		Expect(texts(t, 1)).To(Equal([]string{"4301", "pgbench"}))
		Expect(expansions(t, 1)).To(Equal([]int{1, 0}))
	})

	Describe("notes", func() {
		notes := []model1.Note{
			{Text: "No replication configured.", Color: theme.ColorYellow, Expand: true},
			{Text: "", Color: theme.ColorDim},
			{Text: "Standbys appear here once they connect.", Color: theme.ColorDim},
		}

		It("are drawn from the first row under the header down, where the cursor can not go", func() {
			t.Update(&model1.TableData{Header: header, Notes: notes})

			Expect(t.GetRowCount()).To(Equal(4))
			for i, n := range notes {
				cell := t.GetCell(1+i, 0)
				color, attrs := cellStyle(cell)
				Expect(cell.Text).To(Equal(n.Text))
				Expect(color).To(Equal(n.Color), n.Text)
				Expect(attrs).To(BeZero(), n.Text)
				Expect(cell.NotSelectable).To(BeTrue(), n.Text)
			}
		})

		It("run past the first column only when they expand", func() {
			t.Update(&model1.TableData{Header: header, Notes: notes})

			Expect(t.GetCell(1, 0).Expansion).To(Equal(1))
			Expect(t.GetCell(2, 0).Expansion).To(BeZero())
			Expect(t.GetCell(3, 0).Expansion).To(BeZero())
		})

		It("give way to rows when there are both", func() {
			t.Update(&model1.TableData{Header: header, Rows: sessions, Notes: notes[:1]})

			Expect(t.GetRowCount()).To(Equal(3))
			Expect(texts(t, 1)).To(Equal([]string{"4301", "pgbench", "idle in transaction"}))
			Expect(t.GetCell(1, 0).NotSelectable).To(BeFalse())
		})
	})

	Describe("a failed fetch", func() {
		It("is told in place of rows when no fetch ever succeeded", func() {
			t.Update(&model1.TableData{Header: header, Status: model1.Status{Err: errBoom}})

			cell := t.GetCell(1, 0)
			color, _ := cellStyle(cell)
			Expect(t.GetRowCount()).To(Equal(2))
			Expect(cell.Text).To(Equal("Cannot load: boom"))
			Expect(color).To(Equal(theme.ColorRed))
			Expect(cell.NotSelectable).To(BeTrue())
			Expect(cell.Expansion).To(Equal(1))
		})

		It("is left to the notes to tell when there are notes", func() {
			t.Update(&model1.TableData{
				Header: header,
				Status: model1.Status{Err: errBoom},
				Notes:  []model1.Note{{Text: "pg_stat_statements is not installed", Color: theme.ColorYellow}},
			})

			Expect(t.GetRowCount()).To(Equal(2))
			Expect(t.GetCell(1, 0).Text).To(Equal("pg_stat_statements is not installed"))
		})

		It("gives way to rows the table has all the same", func() {
			t.Update(&model1.TableData{Header: header, Rows: sessions, Status: model1.Status{Err: errBoom}})

			Expect(t.GetRowCount()).To(Equal(3))
			Expect(texts(t, 1)).To(Equal([]string{"4301", "pgbench", "idle in transaction"}))
		})

		It("leaves the rows of the last good fetch in place: they are stale, not gone", func() {
			t.Update(&model1.TableData{Header: header, Rows: sessions, Status: model1.Status{Err: errBoom, LastGood: lastGood}})

			Expect(t.GetRowCount()).To(Equal(3))
			Expect(texts(t, 1)).To(Equal([]string{"4301", "pgbench", "idle in transaction"}))
			Expect(texts(t, 2)).To(Equal([]string{"4302", "psql", "active"}))
		})

		It("adds nothing under the header of a table that went stale with no rows", func() {
			t.Update(&model1.TableData{Header: header, Status: model1.Status{Err: errBoom, LastGood: lastGood}})

			Expect(t.GetRowCount()).To(Equal(1))
		})

		It("goes on the border, and comes off it with the next good fetch", func() {
			t.Update(&model1.TableData{Header: header, Rows: sessions, Status: model1.Status{Err: errBoom, LastGood: lastGood}})
			Expect(t.GetTitle()).To(Equal("[#FF5F5F::b] STALE [-::-] last good 15:04:05 [#FF5F5F]boom[-] "))
			Expect(t.GetBorderColor()).To(Equal(theme.ColorRed))

			t.Update(&model1.TableData{Header: header, Rows: sessions, Status: model1.Status{LastGood: lastGood}})
			Expect(t.GetTitle()).To(BeEmpty())
			Expect(t.GetBorderColor()).To(Equal(theme.ColorBorder))
		})
	})

	It("replaces all of the paint before with the next one", func() {
		t.Update(&model1.TableData{
			Header: header,
			Rows:   append(identified(ids("a", "b", "c")), sessions...),
			Notes:  []model1.Note{{Text: "a note"}},
			Sort:   model1.SortColumn{Name: "PID", Asc: true},
			Status: model1.Status{Err: errBoom},
		})
		Expect(t.GetRowCount()).To(Equal(6))
		Expect(t.GetColumnCount()).To(Equal(3))

		short := model1.Row{}
		short.Add(theme.ColorFg, "postgres", "7.5 MB")
		t.Update(&model1.TableData{Header: model1.Columns("*NAME", "SIZE"), Rows: []model1.Row{short}})

		Expect(t.GetRowCount()).To(Equal(2))
		Expect(t.GetColumnCount()).To(Equal(2))
		Expect(texts(t, 0)).To(Equal([]string{"NAME", "SIZE"}))
		Expect(texts(t, 1)).To(Equal([]string{"postgres", "7.5 MB"}))
		Expect(t.GetTitle()).To(BeEmpty())
	})

	Describe("the cursor across a repaint", func() {
		// repainted paints rows with the identities in before, puts the cursor
		// on row at, paints rows with the identities in now, and returns the
		// row the cursor is on then.
		repainted := func(restore Restore, before []any, at int, now []any) int {
			t := NewTable(restore)
			t.Update(&model1.TableData{Header: header, Rows: identified(before)})
			t.Select(at, 0)
			t.Update(&model1.TableData{Header: header, Rows: identified(now)})
			return cursor(t)
		}

		DescribeTable("under RestoreIndex stays on its row number",
			func(before []any, at int, now []any, want int) {
				Expect(repainted(RestoreIndex, before, at, now)).To(Equal(want))
			},
			Entry("the same rows: the same row", ids("a", "b", "c"), 2, ids("a", "b", "c"), 2),
			Entry("its row moved: it does not follow", ids("a", "b", "c"), 1, ids("c", "b", "a"), 1),
			Entry("its row is gone: on the row that slid into its place", ids("a", "b", "c"), 2, ids("a", "c"), 2),
			Entry("the table shrank below it: left past the end", ids("a", "b", "c", "d"), 4, ids("a", "b"), 4),
			Entry("rows arrive while it is on the header: left there", ids(), 0, ids("a", "b", "c"), 0),
			Entry("no rows at all: left alone", ids("a", "b", "c"), 2, ids(), 2),
			Entry("rows with no identity", ids(nil, nil, nil), 2, ids(nil, nil, nil), 2),
		)

		DescribeTable("under RestoreIndexOrFirst stays on its row number, and from nowhere goes to the first row",
			func(before []any, at int, now []any, want int) {
				Expect(repainted(RestoreIndexOrFirst, before, at, now)).To(Equal(want))
			},
			Entry("the same rows: the same row", ids("a", "b", "c"), 2, ids("a", "b", "c"), 2),
			Entry("its row moved: it does not follow", ids("a", "b", "c"), 1, ids("c", "b", "a"), 1),
			Entry("its row is gone: on the row that slid into its place", ids("a", "b", "c"), 2, ids("a", "c"), 2),
			Entry("the table shrank below it: the first row, not the last", ids("a", "b", "c", "d"), 4, ids("a", "b"), 1),
			Entry("rows arrive while it is on the header: the first row", ids(), 0, ids("a", "b", "c"), 1),
			Entry("no rows at all: left alone", ids("a", "b", "c"), 2, ids(), 2),
			Entry("no rows at all while it is on the header: left there", ids(), 0, ids(), 0),
			Entry("rows with no identity", ids(nil, nil, nil), 2, ids(nil, nil, nil), 2),
		)

		DescribeTable("under RestoreKey follows its row, and without it stays on its row number",
			func(before []any, at int, now []any, want int) {
				Expect(repainted(RestoreKey, before, at, now)).To(Equal(want))
			},
			Entry("the same rows: the same row", ids("a", "b", "c"), 2, ids("a", "b", "c"), 2),
			Entry("its row moved down: it follows", ids("a", "b", "c"), 1, ids("c", "b", "a"), 3),
			Entry("its row moved up: it follows", ids("a", "b", "c"), 3, ids("c", "a", "b"), 1),
			Entry("an identity that is not a string: it follows", ids(session{4301, 10}, session{4302, 10}), 1, ids(session{4302, 10}, session{4301, 10}), 2),
			Entry("two rows share its identity: the first of them", ids("a", "x", "x"), 3, ids("a", "x", "x"), 2),
			Entry("its row is gone: on the row that slid into its place", ids("a", "b", "c"), 2, ids("a", "c"), 2),
			Entry("its row is gone and the table shrank below it: left past the end", ids("a", "b", "c", "d"), 4, ids("a", "b"), 4),
			Entry("rows arrive while it is on the header: left there", ids(), 0, ids("a", "b", "c"), 0),
			Entry("no rows at all: left alone", ids("a", "b", "c"), 2, ids(), 2),
			Entry("its row has no identity: its row number, not the first such row", ids(nil, nil, nil), 2, ids(nil, nil, nil), 2),
			Entry("its row's identity is empty: its row number, not the row with it", ids("", "b", "c"), 1, ids("b", "c", ""), 1),
		)

		DescribeTable("under RestoreKeyOrClamp follows its row, and without it stays on its row number or the last row",
			func(before []any, at int, now []any, want int) {
				Expect(repainted(RestoreKeyOrClamp, before, at, now)).To(Equal(want))
			},
			Entry("the same rows: the same row", ids("a", "b", "c"), 2, ids("a", "b", "c"), 2),
			Entry("its row moved down: it follows", ids("a", "b", "c"), 1, ids("c", "b", "a"), 3),
			Entry("its row moved up: it follows", ids("a", "b", "c"), 3, ids("c", "a", "b"), 1),
			Entry("an identity that is not a string: it follows", ids(session{4301, 10}, session{4302, 10}), 1, ids(session{4302, 10}, session{4301, 10}), 2),
			Entry("two rows share its identity: the first of them", ids("a", "x", "x"), 3, ids("a", "x", "x"), 2),
			Entry("its row is gone: on the row that slid into its place", ids("a", "b", "c"), 2, ids("a", "c"), 2),
			Entry("its row is gone and the table shrank below it: the last row", ids("a", "b", "c", "d"), 4, ids("a", "b"), 2),
			Entry("rows arrive while it is on the header: left there", ids(), 0, ids("a", "b", "c"), 0),
			Entry("no rows at all: left alone", ids("a", "b", "c"), 2, ids(), 2),
			Entry("its row has no identity: its row number, not the first such row", ids(nil, nil, nil), 3, ids(nil, nil, nil), 3),
			Entry("its row's identity is empty: its row number, not the row with it", ids("", "b", "c"), 1, ids("b", "c", ""), 1),
			Entry("its row has no identity and the table shrank below it: the last row", ids("a", nil, nil), 3, ids("a", nil), 2),
		)

		DescribeTable("is on its row number when rows return after a paint with none, whatever row that is now",
			func(restore Restore) {
				t := NewTable(restore)
				t.Update(&model1.TableData{Header: header, Rows: identified(ids("a", "b", "c"))})
				t.Select(2, 0)

				t.Update(&model1.TableData{Header: header})
				Expect(cursor(t)).To(Equal(2), "nothing to put it on")

				t.Update(&model1.TableData{Header: header, Rows: identified(ids("b", "c", "d"))})
				Expect(cursor(t)).To(Equal(2), "b, which it was on, is in row 1")
			},
			Entry("under RestoreIndex", RestoreIndex),
			Entry("under RestoreIndexOrFirst", RestoreIndexOrFirst),
			Entry("under RestoreKey", RestoreKey),
			Entry("under RestoreKeyOrClamp", RestoreKeyOrClamp),
		)

		DescribeTable("is left where it is by a paint of notes and no rows",
			func(restore Restore, at int) {
				t := NewTable(restore)
				t.Update(&model1.TableData{Header: header, Rows: identified(ids("a", "b", "c"))})
				t.Select(at, 0)

				t.Update(&model1.TableData{
					Header: header,
					Notes:  []model1.Note{{Text: "No sessions match the filter.", Color: theme.ColorDim}},
				})

				Expect(cursor(t)).To(Equal(at), "a note is not a row to put it on")
			},
			Entry("under RestoreIndex", RestoreIndex, 3),
			Entry("under RestoreIndexOrFirst", RestoreIndexOrFirst, 3),
			Entry("under RestoreIndexOrFirst, from the header", RestoreIndexOrFirst, 0),
			Entry("under RestoreKey", RestoreKey, 3),
			Entry("under RestoreKeyOrClamp", RestoreKeyOrClamp, 3),
		)
	})
})
