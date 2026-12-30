package view

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
	"github.com/fraser-isbester/tusk/internal/watch/watchtest"
)

// recorder is a health.Reporter that remembers the latest outcome per source.
type recorder struct {
	mu   sync.Mutex
	last map[string]error
	n    map[string]int
}

func (r *recorder) Report(source string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last, r.n = map[string]error{}, map[string]int{}
	}
	r.last[source] = err
	r.n[source]++
}

func (r *recorder) latest(source string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[source], r.last[source]
}

// firstRowText is the text of the first body row's first cell.
func firstRowText(t *tview.Table) string { return t.GetCell(1, 0).Text }

func tableNames(t *tview.Table) []string {
	var out []string
	for r := 1; r < t.GetRowCount(); r++ {
		out = append(out, t.GetCell(r, 1).Text)
	}
	return out
}

func tbl(names ...string) []client.TableInfo {
	out := make([]client.TableInfo, 0, len(names))
	for _, n := range names {
		out = append(out, client.TableInfo{Schema: "public", Name: n, LiveTuples: 1})
	}
	return out
}

// A view tells "no rows" from "fetch failed": a failure keeps the last good
// rows and marks them stale, a first-load failure shows the error instead of
// an empty table, and the next good fetch clears every mark.
var _ = Describe("fetch failure display", func() {
	var (
		v    *Tables
		rec  *recorder
		rows []client.TableInfo
		err  error
	)
	lost := io.ErrUnexpectedEOF

	// fetchOnce runs one refresh+render cycle against the stubbed source.
	fetchOnce := func() {
		v.refresh()
		v.render()
	}

	BeforeEach(func() {
		rec = &recorder{}
		rows, err = nil, nil
		v = NewTablesView(&clienttest.Fake{}, nil)
		v.SetHealth(rec)
		v.fetch = func(context.Context) ([]client.TableInfo, error) { return rows, err }
	})

	Context("on the first load", func() {
		It("shows the error in the title and an inline row, not a bare header", func() {
			err = &pgconn.PgError{Code: "42501", Message: "irrelevant"}
			fetchOnce()

			Expect(v.table.GetTitle()).To(And(ContainSubstring("ERROR"), ContainSubstring("pg_monitor")))
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorRed))
			Expect(firstRowText(v.table)).To(And(ContainSubstring("Cannot load"), ContainSubstring("pg_monitor")))
			Expect(v.table.GetCell(1, 0).NotSelectable).To(BeTrue())
			Expect(v.ItemCount()).To(BeZero())
		})

		It("shows nothing alarming for a genuinely empty result", func() {
			rows = nil
			fetchOnce()

			Expect(v.table.GetTitle()).To(BeEmpty())
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorBorder))
			Expect(v.table.GetRowCount()).To(Equal(1), "header only: no rows, no error")
		})
	})

	Context("after a good load", func() {
		BeforeEach(func() {
			rows = tbl("users", "orders")
			fetchOnce()
			Expect(tableNames(v.table)).To(Equal([]string{"users", "orders"}))
		})

		It("keeps the last good rows and marks them stale when a fetch fails", func() {
			err = lost
			fetchOnce()

			Expect(tableNames(v.table)).To(Equal([]string{"users", "orders"}), "never a blank table")
			Expect(v.ItemCount()).To(Equal(2))
			Expect(v.table.GetTitle()).To(And(
				ContainSubstring("STALE"),
				ContainSubstring("last good"),
				ContainSubstring("connection lost"),
			))
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorRed))
			Expect(firstRowText(v.table)).To(Equal("public"), "no error row displaces real data")
		})

		It("clears every stale mark on the next good fetch, with the fresh rows", func() {
			err = lost
			fetchOnce()
			Expect(v.table.GetTitle()).To(ContainSubstring("STALE"))

			err, rows = nil, tbl("users", "orders", "events")
			fetchOnce()

			Expect(v.table.GetTitle()).To(BeEmpty())
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorBorder))
			Expect(tableNames(v.table)).To(Equal([]string{"users", "orders", "events"}))
		})

		It("keeps the selection through failure and recovery", func() {
			v.table.Select(2, 0)

			err = lost
			fetchOnce()
			sel, _ := v.table.GetSelection()
			Expect(sel).To(Equal(2))

			err = nil
			fetchOnce()
			sel, _ = v.table.GetSelection()
			Expect(sel).To(Equal(2))
		})

		It("a real empty result after recovery shows an empty table, unmarked", func() {
			err = lost
			fetchOnce()
			err, rows = nil, nil
			fetchOnce()

			Expect(v.table.GetTitle()).To(BeEmpty())
			Expect(v.table.GetRowCount()).To(Equal(1))
		})
	})

	It("reports every outcome to the health reporter", func() {
		rows = tbl("users")
		fetchOnce()
		n, got := rec.latest("tables")
		Expect(got).NotTo(HaveOccurred())
		Expect(n).To(Equal(1))

		err = lost
		fetchOnce()
		n, got = rec.latest("tables")
		Expect(got).To(MatchError(lost))
		Expect(n).To(Equal(2))

		err = nil
		fetchOnce()
		_, got = rec.latest("tables")
		Expect(got).NotTo(HaveOccurred())
	})

	It("never surfaces a password carried by an error", func() {
		err = errors.New("bad dsn: host=db password=hunter2 dbname=x")
		fetchOnce()
		Expect(v.table.GetTitle()).NotTo(ContainSubstring("hunter2"))
		Expect(firstRowText(v.table)).NotTo(ContainSubstring("hunter2"))
		Expect(v.table.GetTitle()).To(ContainSubstring("password=***"))
	})

	It("truncates and flattens an unknown error to one line", func() {
		err = errors.New("line one\nline two\t" + strings.Repeat("x", 500))
		fetchOnce()
		Expect(v.table.GetTitle()).To(ContainSubstring("line one line two x"))
		Expect(v.table.GetTitle()).NotTo(ContainSubstring("\n"))
		Expect(v.table.GetTitle()).To(ContainSubstring("..."))
		Expect(len(v.table.GetTitle())).To(BeNumerically("<", 250))
	})

	It("a blocked fetch is bounded by a timeout rather than hanging the loop", func() {
		v.fetch = func(ctx context.Context) ([]client.TableInfo, error) {
			_, ok := ctx.Deadline()
			Expect(ok).To(BeTrue())
			return nil, context.DeadlineExceeded
		}
		fetchOnce()
		Expect(v.table.GetTitle()).To(ContainSubstring("timed out"))
	})
})

// The same marks come from the shared snapshot for the feed-driven views.
var _ = Describe("snapshot view failure display", func() {
	It("Queries keeps rows, marks them stale, and recovers", func() {
		v := NewQueriesView(&clienttest.Fake{}, nil)
		good := watch.Snapshot{At: time.Now(), Queries: []client.Query{activeQuery(1, "app"), activeQuery(2, "app")}}

		v.update(good)
		v.render()
		Expect(v.table.GetRowCount()).To(Equal(3))
		Expect(v.table.GetTitle()).To(BeEmpty())

		v.update(watch.Snapshot{At: time.Now(), QueriesErr: io.EOF})
		v.render()
		Expect(v.table.GetRowCount()).To(Equal(3), "rows survive the failure")
		Expect(v.table.GetTitle()).To(And(ContainSubstring("STALE"), ContainSubstring("connection lost")))

		v.update(good)
		v.render()
		Expect(v.table.GetTitle()).To(BeEmpty())
		Expect(v.table.GetBorderColor()).To(Equal(theme.ColorBorder))
	})

	It("Locks and Transactions fail independently of Queries", func() {
		q, l, t := NewQueriesView(&clienttest.Fake{}, nil), NewLocksView(&clienttest.Fake{}, nil), NewTransactionsView(&clienttest.Fake{}, nil)
		snap := watch.Snapshot{
			At:         time.Now(),
			LocksErr:   &pgconn.PgError{Code: "42501"},
			Queries:    []client.Query{activeQuery(1, "app")},
			Locks:      nil,
			QueriesErr: nil,
		}
		for _, f := range []func(){
			func() { q.update(snap); q.render() },
			func() { l.update(snap); l.render() },
			func() { t.update(snap); t.render() },
		} {
			f()
		}
		Expect(q.table.GetTitle()).To(BeEmpty())
		Expect(t.table.GetTitle()).To(BeEmpty())
		Expect(l.table.GetTitle()).To(And(ContainSubstring("ERROR"), ContainSubstring("pg_monitor")),
			"first load of locks failed: error, not an empty table")
		Expect(firstRowText(l.table)).To(ContainSubstring("Cannot load"))
	})
})

// End to end through the refresh loop: a failing tick leaves stale rows, a
// good tick recovers, driven by hand-fired timers with no sleeping.
var _ = Describe("Tables refresh loop under failure", func() {
	It("goes stale on a failing tick and recovers on the next good one", func() {
		r, _ := watchtest.New(2 * time.Second)
		v := NewTablesView(&clienttest.Fake{}, r)

		var mu sync.Mutex
		rows, err := tbl("users"), error(nil)
		fetched := make(chan struct{}, 16)
		v.fetch = func(context.Context) ([]client.TableInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			fetched <- struct{}{}
			return rows, err
		}
		set := func(rs []client.TableInfo, e error) { mu.Lock(); rows, err = rs, e; mu.Unlock() }

		app := tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		app.SetRoot(v.Table(), true)
		appDone := make(chan struct{})
		go func() { defer close(appDone); _ = app.Run() }()
		DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone })

		// onUI reads view state on the UI goroutine, where render writes it.
		onUI := func(f func()) {
			done := make(chan struct{})
			app.QueueUpdate(func() { f(); close(done) })
			Eventually(done).WithTimeout(2 * time.Second).Should(BeClosed())
		}
		title := func() (s string) { onUI(func() { s = v.table.GetTitle() }); return }
		names := func() (s []string) { onUI(func() { s = tableNames(v.table) }); return }

		v.Start(app)
		Eventually(fetched).WithTimeout(2 * time.Second).Should(Receive())
		Eventually(names).WithTimeout(2 * time.Second).Should(Equal([]string{"users"}))
		Expect(title()).To(BeEmpty())

		set(nil, io.ErrUnexpectedEOF)
		r.Refresh()
		Eventually(fetched).WithTimeout(2 * time.Second).Should(Receive())
		Eventually(title).WithTimeout(2 * time.Second).Should(ContainSubstring("STALE"))
		Expect(names()).To(Equal([]string{"users"}), "stale, not blank")

		set(tbl("users", "orders"), nil)
		r.Refresh()
		Eventually(title).WithTimeout(2 * time.Second).Should(BeEmpty())
		Eventually(names).WithTimeout(2 * time.Second).Should(Equal([]string{"users", "orders"}))
	})
})
