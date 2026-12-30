package view

import (
	"context"
	"errors"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
)

var _ = Describe("slow queries table", func() {
	// statement is one statement of alice's in the database app, changed by
	// edit.
	statement := func(edit func(*client.SlowQuery)) client.SlowQuery {
		s := client.SlowQuery{
			QueryID: 1, Query: "SELECT 1", Database: "app", User: "alice",
			Calls: 4, TotalTime: 1500, MeanTime: 0.05, Rows: 10, SharedBlksHit: 3, SharedBlksRead: 1,
		}
		if edit != nil {
			edit(&s)
		}
		return s
	}
	show := func(rows ...client.SlowQuery) *SlowQueries {
		v := NewSlowQueriesView(&clienttest.Fake{}, nil)
		v.Load(rows)
		return v
	}
	texts := func(v *SlowQueries, row int) []string {
		var out []string
		for col := 0; col < v.table.GetColumnCount(); col++ {
			out = append(out, v.table.GetCell(row, col).Text)
		}
		return out
	}
	colorOf := func(cell *tview.TableCell) tcell.Color {
		color, _, _ := cell.Style.Decompose()
		return color
	}
	cursor := func(v *SlowQueries) int {
		row, _ := v.table.GetSelection()
		return row
	}
	// expectOnly requires the body to be the statements with these query ids
	// and nothing else: a note in place of rows is one line too, so a count
	// of lines would not tell the two apart.
	expectOnly := func(v *SlowQueries, ids ...int64) {
		GinkgoHelper()
		Expect(v.table.GetRowCount()).To(Equal(len(ids) + 1))
		for i, id := range ids {
			Expect(v.table.GetCell(i+1, 0).NotSelectable).To(BeFalse())
			v.table.Select(i+1, 0)
			selected, ok := v.SelectedQuery()
			Expect(ok).To(BeTrue())
			Expect(selected.QueryID).To(Equal(id))
		}
	}

	It("gives the spare width to the statement", func() {
		v := show(statement(nil))
		Expect(texts(v, 0)).To(Equal([]string{"QUERY", "DB", "CALLS", "TOTAL", "MEAN", "ROWS/CALL", "HIT%"}))
		for col := 0; col < v.table.GetColumnCount(); col++ {
			want := 0
			if col == 0 {
				want = 1
			}
			Expect(v.table.GetCell(0, col).Expansion).To(Equal(want), "header %d", col)
			Expect(v.table.GetCell(1, col).Expansion).To(Equal(want), "column %d", col)
		}
	})

	It("shows a statement's numbers in the foreground color", func() {
		v := show(statement(nil))
		Expect(texts(v, 1)).To(Equal([]string{"SELECT 1", "app", "4", "1.5s", "0.05ms", "2", "75.0%"}))
		for col := 0; col < v.table.GetColumnCount(); col++ {
			Expect(colorOf(v.table.GetCell(1, col))).To(Equal(theme.ColorFg), "column %d", col)
		}
	})

	It("shows no rows per call for a statement that was never called", func() {
		v := show(statement(func(s *client.SlowQuery) { s.Calls = 0 }))
		Expect(texts(v, 1)[5]).To(Equal("0"))
	})

	It("mutes the label of a withheld statement and nothing else in its row", func() {
		v := show(statement(func(s *client.SlowQuery) { s.Query = client.InsufficientPrivilegeText }))
		Expect(texts(v, 1)[0]).To(Equal(client.InsufficientPrivilegeText + " (needs pg_read_all_stats)"))
		Expect(colorOf(v.table.GetCell(1, 0))).To(Equal(render.ColorMuted))
		for col := 1; col < v.table.GetColumnCount(); col++ {
			Expect(colorOf(v.table.GetCell(1, col))).To(Equal(theme.ColorFg), "column %d", col)
		}
	})

	It("cuts a statement at 80 characters, counted before its brackets are escaped", func() {
		long := "SELECT a[1], " + strings.Repeat("é", 80)
		v := show(statement(func(s *client.SlowQuery) { s.Query = long }))
		Expect(texts(v, 1)[0]).To(Equal("SELECT a[[:]1], " + strings.Repeat("é", 64) + "..."))

		whole := strings.Repeat("é", 80)
		v = show(statement(func(s *client.SlowQuery) { s.Query = whole }))
		Expect(texts(v, 1)[0]).To(Equal(whole))
	})

	It("shows a dash for a statement without a database, and escapes a database's brackets", func() {
		v := show(
			statement(func(s *client.SlowQuery) { s.Database = "" }),
			statement(func(s *client.SlowQuery) { s.QueryID, s.Database = 2, "a[b]" }),
		)
		Expect(texts(v, 1)[1]).To(Equal("-"))
		Expect(texts(v, 2)[1]).To(Equal("a[[:]b]"))
	})

	Describe("the filter", func() {
		var v *SlowQueries

		BeforeEach(func() {
			v = show(
				statement(nil),
				statement(func(s *client.SlowQuery) {
					s.QueryID, s.User, s.Database = 2, "carol", ""
					s.Query = "SELECT " + strings.Repeat("pad, ", 20) + "needle"
				}),
			)
		})

		It("finds text beyond the cut", func() {
			Expect(texts(v, 2)[0]).NotTo(ContainSubstring("needle"))
			v.SetFilter("needle")
			expectOnly(v, 2)
		})

		It("finds a statement by its user, which has no column", func() {
			v.SetFilter("carol")
			expectOnly(v, 2)
		})

		It("looks in each value on its own", func() {
			v.SetFilter("/^app$")
			expectOnly(v, 1)
		})

		It("does not find a missing database by the dash shown for it", func() {
			v.SetFilter("-")
			Expect(v.table.GetRowCount()).To(Equal(2))
			Expect(v.table.GetCell(1, 0).Text).To(Equal("No statements match the filter."))
			Expect(v.table.GetCell(1, 0).NotSelectable).To(BeTrue())
		})
	})

	// The same statement run by two users is two rows with one query id.
	It("keeps the cursor on a statement by query id, database and user", func() {
		rows := []client.SlowQuery{
			statement(nil),
			statement(func(s *client.SlowQuery) { s.User = "bob" }),
			statement(func(s *client.SlowQuery) { s.Database = "other" }),
		}
		v := show(rows...)
		for row := 1; row <= len(rows); row++ {
			v.table.Select(row, 0)
			v.Load(rows)
			Expect(cursor(v)).To(Equal(row))
		}

		v.table.Select(3, 0)
		v.Load([]client.SlowQuery{rows[2], rows[0], rows[1]})
		Expect(cursor(v)).To(Equal(1))
	})

	Context("when the server has no pg_stat_statements", func() {
		It("shows the help under a yellow first line, every line at its full width", func() {
			v := NewSlowQueriesView(&clienttest.Fake{}, nil)
			v.SetFetch(func(context.Context) ([]client.SlowQuery, error) {
				return nil, &client.ExtensionError{Name: "pg_stat_statements", Err: errors.New("not loaded")}
			})
			v.refresh()
			v.render()

			Expect(v.table.GetRowCount()).To(Equal(len(extensionHelp) + 1))
			for i, line := range extensionHelp {
				cell := v.table.GetCell(i+1, 0)
				Expect(cell.Text).To(Equal(render.EscapeTags(line)), "line %d", i)
				want := theme.ColorFg
				if i == 0 {
					want = theme.ColorYellow
				}
				Expect(colorOf(cell)).To(Equal(want), "line %d", i)
				Expect(cell.Expansion).To(Equal(1), "line %d", i)
				Expect(cell.NotSelectable).To(BeTrue(), "line %d", i)
			}
		})
	})
})
