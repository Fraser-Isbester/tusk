package view

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
	"github.com/fraser-isbester/tusk/internal/watch/watchtest"
)

func colText(t *tview.Table) []string {
	var out []string
	for r := 1; r < t.GetRowCount(); r++ {
		out = append(out, t.GetCell(r, 0).Text)
	}
	return out
}

func dbs(names ...string) []client.DatabaseInfo {
	out := make([]client.DatabaseInfo, 0, len(names))
	for i, n := range names {
		out = append(out, client.DatabaseInfo{Name: n, Size: int64(1000 * (len(names) - i)), Owner: "postgres"})
	}
	return out
}

func roleList(names ...string) []client.RoleInfo {
	out := make([]client.RoleInfo, 0, len(names))
	for _, n := range names {
		out = append(out, client.RoleInfo{Name: n, ConnLimit: -1})
	}
	return out
}

func stmts(ids ...int64) []client.SlowQuery {
	out := make([]client.SlowQuery, 0, len(ids))
	for _, id := range ids {
		out = append(out, client.SlowQuery{
			QueryID: id, Query: "SELECT * FROM t WHERE id = $1", Database: "app", User: "alice",
			Calls: 10, TotalTime: 500, MeanTime: 50, Rows: 20, SharedBlksHit: 9, SharedBlksRead: 1,
		})
	}
	return out
}

// pgss is a stand-in for the error GetSlowQueries returns without the extension.
func pgss() error {
	return &client.ExtensionError{Name: "pg_stat_statements", Err: pgx.ErrNoRows}
}

// listView is what the three views share for these specs.
type listView struct {
	refresh func()
	render  func()
	table   *tview.Table
	filter  func(string)
	count   func() int
	// names are the first-column texts of the body rows.
	names func() []string
	// selected is the identity the view reports for its cursor row.
	selected func() string
	rows     func(n ...string)
	fail     func(error)
	title    func() string
}

var _ = Describe("databases, roles and slow queries", func() {
	var (
		mu     sync.Mutex
		err    error
		rec    *recorder
		dbRows []client.DatabaseInfo
		rlRows []client.RoleInfo
		sqRows []client.SlowQuery
	)
	set := func(f func()) { mu.Lock(); defer mu.Unlock(); f() }
	failure := func() error { mu.Lock(); defer mu.Unlock(); return err }

	build := map[string]func() listView{
		"databases": func() listView {
			v := NewDatabasesView(&clienttest.Fake{}, nil)
			v.SetHealth(rec)
			v.fetch = func(context.Context) ([]client.DatabaseInfo, error) { return dbRows, failure() }
			return listView{
				refresh: v.refresh, render: v.render, table: v.table, filter: v.SetFilter, count: v.ItemCount,
				names:    func() []string { return colText(v.table) },
				selected: func() string { n, _ := v.SelectedDatabase(); return n },
				rows:     func(n ...string) { set(func() { dbRows = dbs(n...) }) },
				fail:     func(e error) { set(func() { err = e }) },
				title:    v.table.GetTitle,
			}
		},
		"roles": func() listView {
			v := NewRolesView(&clienttest.Fake{}, nil)
			v.SetHealth(rec)
			v.fetch = func(context.Context) ([]client.RoleInfo, error) { return rlRows, failure() }
			return listView{
				refresh: v.refresh, render: v.render, table: v.table, filter: v.SetFilter, count: v.ItemCount,
				names:    func() []string { return colText(v.table) },
				selected: func() string { n, _ := v.SelectedRole(); return n },
				rows:     func(n ...string) { set(func() { rlRows = roleList(n...) }) },
				fail:     func(e error) { set(func() { err = e }) },
				title:    v.table.GetTitle,
			}
		},
		"slow queries": func() listView {
			v := NewSlowQueriesView(&clienttest.Fake{}, nil)
			v.SetHealth(rec)
			v.fetch = func(context.Context) ([]client.SlowQuery, error) { return sqRows, failure() }
			// Slow rows are named q1, q2, ... after their query id.
			byID := func(q client.SlowQuery) string { return "q" + strconv.FormatInt(q.QueryID, 10) }
			return listView{
				refresh: v.refresh, render: v.render, table: v.table, filter: v.SetFilter, count: v.ItemCount,
				names: func() []string {
					out := make([]string, 0, len(v.shown))
					for i := range v.shown {
						out = append(out, byID(v.shown[i]))
					}
					return out
				},
				selected: func() string { q, _ := v.SelectedQuery(); return byID(q) },
				rows: func(n ...string) {
					want := make([]int64, 0, len(n))
					for _, k := range n {
						id, _ := strconv.ParseInt(k[1:], 10, 64)
						want = append(want, id)
					}
					set(func() { sqRows = stmts(want...) })
				},
				fail:  func(e error) { set(func() { err = e }) },
				title: v.table.GetTitle,
			}
		},
	}
	first := map[string][3]string{
		"databases":    {"alpha", "beta", "gamma"},
		"roles":        {"alpha", "beta", "gamma"},
		"slow queries": {"q1", "q2", "q3"},
	}
	extra := map[string]string{"databases": "zeta", "roles": "zeta", "slow queries": "q9"}

	for name, mk := range build {
		Describe(name, func() {
			var v listView
			cycle := func() { v.refresh(); v.render() }

			BeforeEach(func() {
				rec = &recorder{}
				set(func() { err, dbRows, rlRows, sqRows = nil, nil, nil, nil })
				v = mk()
				n := first[name]
				v.rows(n[0], n[1], n[2])
				cycle()
			})

			It("lists the rows and counts them", func() {
				n := first[name]
				Expect(v.names()).To(Equal([]string{n[0], n[1], n[2]}))
				Expect(v.count()).To(Equal(3))
				Expect(v.title()).To(BeEmpty())
			})

			It("keeps the last good rows and marks them stale when a fetch fails, then recovers", func() {
				n := first[name]
				v.fail(io.ErrUnexpectedEOF)
				cycle()
				Expect(v.names()).To(Equal([]string{n[0], n[1], n[2]}))
				Expect(v.title()).To(And(ContainSubstring("STALE"), ContainSubstring("connection lost")))
				Expect(v.table.GetBorderColor()).To(Equal(theme.ColorRed))

				v.fail(nil)
				v.rows(n[0], n[1])
				cycle()
				Expect(v.names()).To(Equal([]string{n[0], n[1]}))
				Expect(v.title()).To(BeEmpty())
				Expect(v.table.GetBorderColor()).To(Equal(theme.ColorBorder))
			})

			It("shows the error, not a bare header, when the first load fails", func() {
				v = mk()
				v.fail(io.ErrUnexpectedEOF)
				cycle()
				Expect(firstRowText(v.table)).To(ContainSubstring("Cannot load"))
				Expect(v.count()).To(BeZero())
			})

			It("reports every outcome to the health reporter", func() {
				src := map[string]string{"databases": "databases", "roles": "roles", "slow queries": "slow queries"}[name]
				n, got := rec.latest(src)
				Expect(got).NotTo(HaveOccurred())
				Expect(n).To(Equal(1))
				v.fail(io.ErrUnexpectedEOF)
				cycle()
				_, got = rec.latest(src)
				Expect(got).To(MatchError(io.ErrUnexpectedEOF))
			})

			It("keeps the cursor on the same row when rows are added above it", func() {
				n := first[name]
				v.table.Select(2, 0)
				Expect(v.selected()).To(Equal(n[1]))

				v.rows(extra[name], n[0], n[1], n[2])
				cycle()
				Expect(v.selected()).To(Equal(n[1]), "selection follows the row, not the row number")
			})

			It("keeps the cursor row through failure and recovery", func() {
				n := first[name]
				v.table.Select(3, 0)
				v.fail(io.ErrUnexpectedEOF)
				cycle()
				Expect(v.selected()).To(Equal(n[2]))
				v.fail(nil)
				cycle()
				Expect(v.selected()).To(Equal(n[2]))
			})

			It("reports the filtered row, not the unfiltered one, as selected", func() {
				if name == "slow queries" {
					Skip("filtering slow queries is covered by its presentation specs")
				}
				n := first[name]
				v.filter(n[2])
				Expect(v.names()).To(Equal([]string{n[2]}))
				v.table.Select(1, 0)
				Expect(v.selected()).To(Equal(n[2]))
			})
		})
	}

	Describe("slow queries presentation", func() {
		var v *SlowQueries
		BeforeEach(func() {
			rec = &recorder{}
			set(func() { err, sqRows = nil, nil })
			v = NewSlowQueriesView(&clienttest.Fake{}, nil)
			v.SetHealth(rec)
			v.fetch = func(context.Context) ([]client.SlowQuery, error) { return sqRows, failure() }
		})
		cycle := func() { v.refresh(); v.render() }
		body := func() string { return strings.Join(colText(v.table), "\n") }

		Context("when pg_stat_statements is missing or not preloaded", func() {
			BeforeEach(func() { set(func() { err = pgss() }); cycle() })

			It("explains how to enable it instead of showing an empty table or a raw error", func() {
				Expect(body()).To(And(
					ContainSubstring("pg_stat_statements is not available"),
					ContainSubstring("shared_preload_libraries = 'pg_stat_statements'"),
					ContainSubstring("Restart PostgreSQL"),
					ContainSubstring("CREATE EXTENSION pg_stat_statements;"),
				))
				Expect(body()).NotTo(ContainSubstring("Cannot load"))
				Expect(body()).NotTo(ContainSubstring("no rows in result set"))
				Expect(v.ItemCount()).To(BeZero())
				for r := 1; r < v.table.GetRowCount(); r++ {
					Expect(v.table.GetCell(r, 0).NotSelectable).To(BeTrue(), "the guidance is not a row to drill into")
				}
				_, ok := v.SelectedQuery()
				Expect(ok).To(BeFalse())
			})

			It("does not mark the connection degraded: the server answered", func() {
				n, got := rec.latest("slow queries")
				Expect(n).To(Equal(1))
				Expect(got).NotTo(HaveOccurred())
			})

			It("goes away once the extension is enabled", func() {
				set(func() { err, sqRows = nil, stmts(1) })
				cycle()
				Expect(body()).NotTo(ContainSubstring("pg_stat_statements is not available"))
				Expect(v.ItemCount()).To(Equal(1))
				Expect(v.table.GetTitle()).To(BeEmpty())
			})
		})

		It("keeps stale rows rather than the guidance if the extension disappears later", func() {
			set(func() { sqRows = stmts(1) })
			cycle()
			set(func() { err = pgss() })
			cycle()
			Expect(v.ItemCount()).To(Equal(1))
			Expect(body()).NotTo(ContainSubstring("shared_preload_libraries"))
			Expect(v.table.GetTitle()).To(ContainSubstring("STALE"))
		})

		It("says so when the extension works but has recorded nothing, and when a filter matches nothing", func() {
			cycle()
			Expect(body()).To(ContainSubstring("has not recorded any statements"))
			Expect(v.table.GetTitle()).To(BeEmpty())

			set(func() { sqRows = stmts(1) })
			cycle()
			v.SetFilter("nothing-matches-this")
			Expect(body()).To(ContainSubstring("No statements match the filter"))
		})

		It("shows other users' hidden statements as a muted privilege note, never a raw placeholder alone", func() {
			set(func() {
				sqRows = []client.SlowQuery{{Query: client.InsufficientPrivilegeText, Database: "app", User: "bob", Calls: 3, TotalTime: 5}}
			})
			cycle()
			Expect(body()).To(ContainSubstring("pg_read_all_stats"))
			fg, _, _ := v.table.GetCell(1, 0).Style.Decompose()
			Expect(fg).To(Equal(render.ColorMuted))
			v.table.Select(1, 0)
			q, ok := v.SelectedQuery()
			Expect(ok).To(BeTrue())
			Expect(q.Restricted()).To(BeTrue())
		})

		It("flattens multi-line text, escapes brackets, and filters on the whole statement and the database", func() {
			set(func() {
				sqRows = []client.SlowQuery{{
					QueryID: 9, Database: "billing", User: "carol", Calls: 1,
					Query: "SELECT a[1]\nFROM   t\n" + strings.Repeat("-- pad\n", 30) + "WHERE needle = $1",
				}}
			})
			cycle()
			Expect(body()).To(HavePrefix("SELECT a[[:]1] FROM t"))
			Expect(body()).NotTo(ContainSubstring("\n "))

			v.SetFilter("needle") // beyond the 80 character cut in the table
			Expect(v.ItemCount()).To(Equal(1))
			Expect(colText(v.table)).To(HaveLen(1))
			v.SetFilter("billing")
			Expect(colText(v.table)).To(HaveLen(1))
			v.SetFilter("carol")
			Expect(colText(v.table)).To(HaveLen(1))
			v.SetFilter("zzz")
			Expect(strings.Join(colText(v.table), "")).To(ContainSubstring("No statements match"))
		})

		It("formats sub-millisecond and long times legibly", func() {
			Expect(render.FormatMillis(0.05)).To(Equal("0.05ms"))
			Expect(render.FormatMillis(42.4)).To(Equal("42ms"))
			Expect(render.FormatMillis(1500)).To(Equal("1.5s"))
		})
	})

	Describe("slow query detail", func() {
		var tv *tview.Application
		BeforeEach(func() { tv = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8")) })

		text := func(f *tview.Flex) string {
			var b strings.Builder
			var walk func(p tview.Primitive)
			walk = func(p tview.Primitive) {
				switch x := p.(type) {
				case *tview.TextView:
					b.WriteString(x.GetText(true))
					b.WriteString("\n")
				case *tview.Flex:
					for i := 0; i < x.GetItemCount(); i++ {
						walk(x.GetItem(i))
					}
				}
			}
			walk(f)
			return b.String()
		}

		It("shows the complete normalized query, formatted, with calls, times, rows and block stats", func() {
			long := "SELECT " + strings.Repeat("col_name, ", 60) + "last_col FROM big_table WHERE id = $1 AND tail_marker = $2"
			q := client.SlowQuery{
				QueryID: 77, Query: long, Database: "app", User: "alice", Calls: 40, TotalTime: 8000, MeanTime: 200,
				Rows: 400, SharedBlksHit: 900, SharedBlksRead: 100, SharedBlksDirtied: 5, SharedBlksWritten: 2,
			}
			got := text(NewSlowQueryDetailView(q, tv, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)).Flex)

			Expect(got).To(ContainSubstring("tail_marker = $2"), "text beyond 200 characters is not cut")
			Expect(got).To(ContainSubstring("\nFROM big_table"), "formatted onto clause lines")
			for _, want := range []string{"app", "alice", "77", "40", "8.0s", "200ms", "400", "10", "900", "100", "5", "2", "90.0%", "12:00:00"} {
				Expect(got).To(ContainSubstring(want))
			}
		})

		It("explains a withheld statement instead of printing the placeholder bare", func() {
			q := client.SlowQuery{Query: client.InsufficientPrivilegeText, Calls: 1}
			got := text(NewSlowQueryDetailView(q, tv, time.Now()).Flex)
			Expect(got).To(And(ContainSubstring("pg_read_all_stats"), ContainSubstring("GRANT")))
		})

		It("cycles focus between its three panes with Tab", func() {
			f := NewSlowQueryDetailView(client.SlowQuery{Query: "SELECT 1"}, tv, time.Now())
			Expect(f.GetInputCapture()).NotTo(BeNil())
			tab := tcell.NewEventKey(tcell.KeyTab, 0, tcell.ModNone)
			Expect(f.GetInputCapture()(tab)).To(BeNil(), "Tab is consumed by pane navigation")
		})
	})

	Describe("refresh loop", func() {
		var (
			r       *watch.Refresher
			timers  *watchtest.Timers
			v       *SlowQueries
			app     *tview.Application
			fetched chan struct{}
		)
		const wait = 2 * time.Second

		BeforeEach(func() {
			r, timers = watchtest.New(2 * time.Second)
			v = NewSlowQueriesView(&clienttest.Fake{}, r)
			fetched = make(chan struct{}, 16)
			v.fetch = func(context.Context) ([]client.SlowQuery, error) {
				fetched <- struct{}{}
				return nil, nil
			}
			app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
			app.SetRoot(v.Table(), true)
			appDone := make(chan struct{})
			go func() { defer close(appDone); _ = app.Run() }()
			DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone })

			v.Start(app)
			Eventually(fetched).WithTimeout(wait).Should(Receive(), "initial load")
		})

		It("follows its slow cadence, never faster than the shared interval", func() {
			Expect(timers.Count()).To(Equal(1))
			Expect(timers.Period(0)).To(Equal(10 * time.Second))
		})

		It("does not refetch while paused, and refetches on resume", func() {
			r.SetPaused(true)
			timers.FirePaused(0)
			Expect(fetched).NotTo(Receive())
			r.SetPaused(false)
			Eventually(fetched).WithTimeout(wait).Should(Receive())
		})

		It("a second Start replaces the first loop and Stop is idempotent", func() {
			v.Start(app)
			Eventually(fetched).WithTimeout(wait).Should(Receive())
			r.Refresh()
			Eventually(fetched).WithTimeout(wait).Should(Receive())
			Expect(fetched).NotTo(Receive())
			v.Stop()
			v.Stop()
		})
	})
})
