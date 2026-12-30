package model

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"
	"github.com/onsi/gomega/types"

	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/model1"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/watch"
	"github.com/fraser-isbester/tusk/internal/watch/watchtest"
)

// wait bounds how long a spec waits for a loop to do what it was just asked
// to. Nothing waits that long unless it is about to fail.
const wait = 5 * time.Second

var (
	errBoom = errors.New("boom")
	// takenAt is when the snapshots these specs fold were taken.
	takenAt = time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
)

// item is the resource the tables in these specs hold.
type item struct {
	name   string
	n      int
	hidden bool     // the renderers show nothing for it
	tags   []string // what a filter is tested against, in place of the cells
}

// items returns one item per name, numbered from 1 in the order given.
func items(names ...string) []item {
	out := make([]item, len(names))
	for i, name := range names {
		out[i] = item{name: name, n: i + 1}
	}
	return out
}

// plain renders an item as its name and its number.
type plain struct{}

func (plain) Header() model1.Header { return model1.Columns("*NAME", "N") }

func (plain) Render(o item, row *model1.Row) bool {
	if o.hidden {
		return false
	}
	row.ID = o.name
	row.Add(tcell.ColorWhite, o.name, strconv.Itoa(o.n))
	row.Match = o.tags
	return true
}

// withHistory is plain for a table that goes on showing rows after they end.
type withHistory struct{ plain }

func (withHistory) RenderHistory(o item, row *model1.Row) bool {
	if o.hidden {
		return false
	}
	row.ID = o.name
	row.Add(tcell.ColorGray, o.name, "ended")
	return true
}

// sortable is withHistory for a table that can be ordered by either column.
type sortable struct{ withHistory }

func (sortable) Less(column string) func(a, b item) bool {
	switch column {
	case "NAME":
		return func(a, b item) bool { return a.name < b.name }
	case "N":
		return func(a, b item) bool { return a.n < b.n }
	}
	return nil
}

var (
	_ render.Renderer[item]        = plain{}
	_ render.HistoryRenderer[item] = withHistory{}
	_ render.Sorter[item]          = sortable{}
)

// drawn returns the first cell of every row in data: the names a paint
// would show, top to bottom.
func drawn(data *model1.TableData) []string {
	out := make([]string, len(data.Rows))
	for i, row := range data.Rows {
		out[i] = row.Cells[0].Text
	}
	return out
}

// source is a dao.Lister whose answer the spec sets. It counts its calls.
type source struct {
	mu    sync.Mutex
	rows  []item
	err   error
	calls int
}

func (s *source) List(context.Context) ([]item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.rows, s.err
}

func (s *source) answer(rows []item, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows, s.err = rows, err
}

func (s *source) listed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// folder is a dao.Folder whose answer the spec sets. It remembers when each
// snapshot it was handed was taken.
type folder struct {
	mu            sync.Mutex
	rows, history []item
	err           error
	seen          []time.Time
}

func (f *folder) Fold(snap watch.Snapshot) (rows, history []item, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, snap.At)
	return f.rows, f.history, f.err
}

func (f *folder) answer(rows, history []item, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows, f.history, f.err = rows, history, err
}

func (f *folder) folded() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.seen...)
}

// foldFunc adapts a function to a dao.Folder, as dao.ListFunc does for a
// dao.Lister.
type foldFunc func(snap watch.Snapshot) (rows, history []item, err error)

func (f foldFunc) Fold(snap watch.Snapshot) (rows, history []item, err error) { return f(snap) }

// stubFeed is a watch.Feed whose snapshots the spec publishes by hand. It
// counts its subscribers and signals each one that leaves.
type stubFeed struct {
	hub  watch.Hub
	mu   sync.Mutex
	subs int
	left chan struct{}
}

func newStubFeed() *stubFeed { return &stubFeed{left: make(chan struct{}, 16)} }

func (f *stubFeed) Subscribe() (<-chan watch.Snapshot, func()) {
	snaps, cancel := f.hub.Subscribe()
	f.mu.Lock()
	f.subs++
	f.mu.Unlock()
	return snaps, func() {
		cancel()
		f.left <- struct{}{}
	}
}

func (f *stubFeed) Latest() (watch.Snapshot, bool) { return f.hub.Latest() }
func (f *stubFeed) Refresh()                       {}

func (f *stubFeed) subscribed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subs
}

// report is one fetch outcome a table told the health tracker.
type report struct {
	source string
	err    error
}

// reporter is a health.Reporter that remembers every report, in order.
type reporter struct {
	mu   sync.Mutex
	seen []report
}

func (r *reporter) Report(source string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, report{source, err})
}

func (r *reporter) reports() []report {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]report(nil), r.seen...)
}

// between matches a time stamped by something that ran after from and
// before to.
func between(from, to time.Time) types.GomegaMatcher {
	return And(BeTemporally(">=", from), BeTemporally("<=", to))
}

// notify returns a changed callback for Watch and the channel it signals on,
// once for each call. Every spec makes its own, so a loop only ever signals
// the spec that started it. The channel has room for more rounds than any
// spec runs, so the callback never holds a loop up.
func notify() (changed func(), calls chan struct{}) {
	calls = make(chan struct{}, 16)
	return func() { calls <- struct{}{} }, calls
}

// stopsWhatItStarts fails the spec it is called from if a goroutine started
// after the call is still running once the rest of the spec's cleanup is
// done. Cleanups run last in, first out, so call it before deferring any.
func stopsWhatItStarts() {
	running := gleak.Goroutines()
	DeferCleanup(func() {
		Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
	})
}

// A view's own specs fill a table by hand and never start its loop, so what
// a table holds and how it is looked at must work without one.
var _ = Describe("Table", func() {
	var (
		src *folder
		tbl *Table[item]
	)

	BeforeEach(func() {
		src = &folder{}
		tbl = NewFed[item](src, nil)
	})

	Describe("the rows it holds", func() {
		It("starts with none, and has not fetched", func() {
			Expect(tbl.Rows()).To(BeEmpty())
			Expect(tbl.History()).To(BeEmpty())
			Expect(tbl.Count()).To(BeZero())
			Expect(tbl.Status()).To(BeZero())
		})

		It("takes rows through Load as a fetch that succeeded would", func() {
			before := time.Now()
			tbl.Load(items("a", "b"))
			after := time.Now()

			Expect(tbl.Rows()).To(Equal(items("a", "b")))
			Expect(tbl.Status().Err).NotTo(HaveOccurred())
			Expect(tbl.Status().LastGood).To(between(before, after))
		})

		It("clears the error of a failed fetch on Load", func() {
			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt})
			Expect(tbl.Status().Err).To(MatchError(errBoom))

			tbl.Load(items("a"))

			Expect(tbl.Status().Err).NotTo(HaveOccurred())
			Expect(tbl.Status().Loaded()).To(BeTrue())
		})

		It("takes rows through SetRows and leaves the fetch status alone", func() {
			tbl.SetRows(items("a", "b"))

			Expect(tbl.Rows()).To(Equal(items("a", "b")))
			Expect(tbl.Status()).To(BeZero(), "still not fetched")

			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt})
			tbl.SetRows(items("c"))

			Expect(tbl.Rows()).To(Equal(items("c")))
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom}), "still failed")
		})

		It("takes the ended rows through SetHistory and leaves the rest alone", func() {
			tbl.SetRows(items("a"))
			tbl.SetHistory(items("x", "y"))

			Expect(tbl.History()).To(Equal(items("x", "y")))
			Expect(tbl.Rows()).To(Equal(items("a")))
			Expect(tbl.Status()).To(BeZero())
		})

		It("counts the rows it holds, whatever the renderer or a filter hides, and not the ended ones", func() {
			tbl.SetRows([]item{{name: "a"}, {name: "b", hidden: true}, {name: "c"}})
			tbl.SetHistory(items("x", "y"))

			data, _ := tbl.Peek(Options[item]{Renderer: withHistory{}, Filter: "a"})

			Expect(drawn(data)).To(Equal([]string{"a"}))
			Expect(tbl.Count()).To(Equal(3))
		})
	})

	Describe("Peek", func() {
		bob, alice, carol := item{name: "bob", n: 3}, item{name: "alice", n: 1}, item{name: "carol", n: 2}

		BeforeEach(func() {
			tbl.SetRows([]item{bob, alice, carol})
		})

		// names paints the table with a filter and returns the names drawn.
		names := func(filter string) []string {
			data, _ := tbl.Peek(Options[item]{Renderer: plain{}, Filter: filter})
			return drawn(data)
		}

		It("takes the header from the renderer", func() {
			data, _ := tbl.Peek(Options[item]{Renderer: plain{}})

			Expect(data.Header).To(Equal(model1.Header{{Name: "NAME", Expand: true}, {Name: "N"}}))
		})

		It("hands on each row as the renderer filled it, in the order the rows are held", func() {
			data, _ := tbl.Peek(Options[item]{Renderer: plain{}})

			Expect(drawn(data)).To(Equal([]string{"bob", "alice", "carol"}))
			Expect(data.Rows[0]).To(Equal(model1.Row{
				ID:    "bob",
				Cells: []model1.Cell{{Text: "bob", Color: tcell.ColorWhite}, {Text: "3", Color: tcell.ColorWhite}},
			}))
		})

		It("has a header and no rows for a table that holds none", func() {
			tbl.SetRows(nil)

			data, shown := tbl.Peek(Options[item]{Renderer: plain{}})

			Expect(data.Header).To(HaveLen(2))
			Expect(data.Rows).To(BeEmpty())
			Expect(shown).To(BeEmpty())
		})

		It("leaves out a row the renderer declines", func() {
			tbl.SetRows([]item{bob, {name: "autovacuum", hidden: true}, alice})

			data, shown := tbl.Peek(Options[item]{Renderer: plain{}})

			Expect(data.Rows).To(HaveLen(2))
			Expect(drawn(data)).To(Equal([]string{"bob", "alice"}))
			Expect(shown).To(Equal([]item{bob, alice}))
		})

		It("returns the resource behind each row drawn, in step with the rows", func() {
			tbl.SetRows([]item{bob, {name: "autovacuum", hidden: true}, alice, carol})

			data, shown := tbl.Peek(Options[item]{Renderer: plain{}, Filter: "!alice"})

			Expect(drawn(data)).To(Equal([]string{"bob", "carol"}))
			Expect(shown).To(Equal([]item{bob, carol}))
		})

		Describe("the filter", func() {
			DescribeTable("keeps the rows with a cell that matches",
				func(filter string, want []string) {
					Expect(names(filter)).To(Equal(want))
				},
				Entry("no filter: every row", "", []string{"bob", "alice", "carol"}),
				Entry("text in the first cell", "ali", []string{"alice"}),
				Entry("text in another cell", "3", []string{"bob"}),
				Entry("text in any case", "CAROL", []string{"carol"}),
				Entry("text that no cell holds", "dave", []string{}),
				Entry("inverted: the rows with no cell that matches", "!ali", []string{"bob", "carol"}),
				Entry("a regular expression, tested against each cell on its own", "/^(bob|2)$", []string{"bob", "carol"}),
			)

			It("tests a row's Match values in place of its cells when it has them", func() {
				tbl.SetRows([]item{
					{name: "orders", n: 1, tags: []string{"public", "owner kim"}},
					{name: "kim", n: 2},
				})

				Expect(names("kim")).To(Equal([]string{"orders", "kim"}), "one by a match value, one by a cell")
				Expect(names("/^public$")).To(Equal([]string{"orders"}), "each value is tested on its own")
				Expect(names("orders")).To(BeEmpty(), "the cells of a row with match values are not searched")
			})

			It("takes an empty Match for a row with nothing to search, not for a row to search by its cells", func() {
				tbl.SetRows([]item{{name: "orders", n: 1, tags: []string{}}})

				Expect(names("orders")).To(BeEmpty())
				Expect(names("")).To(Equal([]string{"orders"}))
			})

			It("uses Options.Match in place of the filter syntax when given one", func() {
				var asked []string
				exactName := func(filter string) func(*model1.Row) bool {
					asked = append(asked, filter)
					return func(row *model1.Row) bool { return row.Cells[0].Text == filter }
				}
				peek := func(filter string) []string {
					data, _ := tbl.Peek(Options[item]{Renderer: plain{}, Filter: filter, Match: exactName})
					return drawn(data)
				}

				Expect(peek("alice")).To(Equal([]string{"alice"}))
				Expect(peek("ali")).To(BeEmpty(), "the usual syntax would have found alice")
				Expect(peek("!bob")).To(BeEmpty(), "the usual syntax would have kept alice and carol")
				Expect(asked).To(Equal([]string{"alice", "ali", "!bob"}), "it is given the filter as typed")
			})
		})

		Describe("the rows that have ended", func() {
			zed, amy := item{name: "zed", n: 9}, item{name: "amy", n: 8}

			BeforeEach(func() {
				tbl.SetHistory([]item{zed, amy})
			})

			It("come after the live rows, as RenderHistory renders them", func() {
				data, shown := tbl.Peek(Options[item]{Renderer: withHistory{}})

				Expect(drawn(data)).To(Equal([]string{"bob", "alice", "carol", "zed", "amy"}))
				Expect(data.Rows[3]).To(Equal(model1.Row{
					ID:    "zed",
					Cells: []model1.Cell{{Text: "zed", Color: tcell.ColorGray}, {Text: "ended", Color: tcell.ColorGray}},
				}))
				Expect(shown).To(Equal([]item{bob, alice, carol, zed, amy}))
			})

			It("are not shown by a renderer that does not render history", func() {
				data, shown := tbl.Peek(Options[item]{Renderer: plain{}})

				Expect(drawn(data)).To(Equal([]string{"bob", "alice", "carol"}))
				Expect(shown).To(Equal([]item{bob, alice, carol}))
			})

			It("are filtered like any row", func() {
				data, shown := tbl.Peek(Options[item]{Renderer: withHistory{}, Filter: "/^(amy|bob)$"})

				Expect(drawn(data)).To(Equal([]string{"bob", "amy"}))
				Expect(shown).To(Equal([]item{bob, amy}))
			})

			It("are left out when RenderHistory declines them", func() {
				tbl.SetHistory([]item{zed, {name: "autovacuum", hidden: true}, amy})

				data, _ := tbl.Peek(Options[item]{Renderer: withHistory{}})

				Expect(drawn(data)).To(Equal([]string{"bob", "alice", "carol", "zed", "amy"}))
			})

			It("are never reordered: only the live rows are sorted", func() {
				data, _ := tbl.Peek(Options[item]{Renderer: sortable{}, Sort: model1.SortColumn{Name: "NAME", Asc: true}})

				Expect(drawn(data)).To(Equal([]string{"alice", "bob", "carol", "zed", "amy"}))
				Expect(tbl.History()).To(Equal([]item{zed, amy}))
			})
		})

		Describe("the order", func() {
			// sorted paints the table ordered by sort and returns the names drawn.
			sorted := func(r render.Renderer[item], sort model1.SortColumn) []string {
				data, _ := tbl.Peek(Options[item]{Renderer: r, Sort: sort})
				return drawn(data)
			}

			DescribeTable("follows a column the renderer sorts by",
				func(sort model1.SortColumn, want []string) {
					Expect(sorted(sortable{}, sort)).To(Equal(want))
				},
				Entry("ascending", model1.SortColumn{Name: "NAME", Asc: true}, []string{"alice", "bob", "carol"}),
				Entry("descending, the other way round", model1.SortColumn{Name: "NAME"}, []string{"carol", "bob", "alice"}),
				Entry("another column, ascending", model1.SortColumn{Name: "N", Asc: true}, []string{"alice", "carol", "bob"}),
				Entry("another column, descending", model1.SortColumn{Name: "N"}, []string{"bob", "carol", "alice"}),
			)

			DescribeTable("is the order the rows are held in",
				func(r render.Renderer[item], sort model1.SortColumn) {
					Expect(sorted(r, sort)).To(Equal([]string{"bob", "alice", "carol"}))
					Expect(tbl.Rows()).To(Equal([]item{bob, alice, carol}))
				},
				Entry("when no column is named", sortable{}, model1.SortColumn{Asc: true}),
				Entry("when the renderer does not sort by the column", sortable{}, model1.SortColumn{Name: "SIZE", Asc: true}),
				Entry("when the renderer does not sort at all", withHistory{}, model1.SortColumn{Name: "NAME", Asc: true}),
			)

			It("keeps rows that are equal in the order they were, when ascending", func() {
				tbl.SetRows([]item{{name: "bob", n: 1}, {name: "alice", n: 1}, {name: "carol", n: 0}})

				Expect(sorted(sortable{}, model1.SortColumn{Name: "N", Asc: true})).To(Equal([]string{"carol", "bob", "alice"}))
			})

			It("reorders the rows the table holds, not a copy, so the order stays put between paints", func() {
				Expect(sorted(sortable{}, model1.SortColumn{Name: "N", Asc: true})).To(Equal([]string{"alice", "carol", "bob"}))

				Expect(tbl.Rows()).To(Equal([]item{alice, carol, bob}))
				Expect(sorted(sortable{}, model1.SortColumn{})).To(Equal([]string{"alice", "carol", "bob"}))
			})

			It("orders the rows before the filter drops any", func() {
				data, shown := tbl.Peek(Options[item]{
					Renderer: sortable{},
					Filter:   "!carol",
					Sort:     model1.SortColumn{Name: "NAME", Asc: true},
				})

				Expect(drawn(data)).To(Equal([]string{"alice", "bob"}))
				Expect(shown).To(Equal([]item{alice, bob}))
				Expect(tbl.Rows()).To(Equal([]item{alice, bob, carol}))
			})
		})

		DescribeTable("passes the order asked for through to the paint, sorted by it or not",
			func(r render.Renderer[item], sort model1.SortColumn) {
				data, _ := tbl.Peek(Options[item]{Renderer: r, Sort: sort})

				Expect(data.Sort).To(Equal(sort))
			},
			Entry("a column the renderer sorts by", sortable{}, model1.SortColumn{Name: "N", Asc: true}),
			Entry("a column it does not sort by", sortable{}, model1.SortColumn{Name: "SIZE"}),
			Entry("a renderer that does not sort", plain{}, model1.SortColumn{Name: "NAME", Asc: true}),
			Entry("no order", plain{}, model1.SortColumn{}),
		)

		It("passes the fetch status through to the paint", func() {
			data, _ := tbl.Peek(Options[item]{Renderer: plain{}})
			Expect(data.Status).To(BeZero(), "not fetched yet")

			src.answer(items("a"), nil, nil)
			tbl.Fold(watch.Snapshot{At: takenAt})
			data, _ = tbl.Peek(Options[item]{Renderer: plain{}})
			Expect(data.Status).To(Equal(model1.Status{LastGood: takenAt}))

			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt.Add(time.Minute)})
			data, _ = tbl.Peek(Options[item]{Renderer: plain{}})
			Expect(data.Status).To(Equal(model1.Status{Err: errBoom, LastGood: takenAt}))
			Expect(drawn(data)).To(Equal([]string{"a"}), "with the rows the failure left in place")
		})
	})
})

var _ = Describe("a polled Table", func() {
	var (
		clock    *watch.Refresher
		timers   *watchtest.Timers
		src      *source
		rec      *reporter
		tbl      *Table[item]
		onChange func()
		changed  chan struct{}
	)

	BeforeEach(func() {
		stopsWhatItStarts()
		clock, timers = watchtest.New(2 * time.Second)
		src, rec = &source{}, &reporter{}
		onChange, changed = notify()
		tbl = NewPolled[item](src, clock, 0, "things")
		tbl.SetHealth(rec)
		DeferCleanup(tbl.Stop)
	})

	Describe("Refresh", func() {
		It("lists the rows and stamps the status with the time", func() {
			src.answer(items("a", "b"), nil)

			before := time.Now()
			tbl.Refresh()
			after := time.Now()

			Expect(tbl.Rows()).To(Equal(items("a", "b")))
			Expect(tbl.Count()).To(Equal(2))
			Expect(tbl.Status().Err).NotTo(HaveOccurred())
			Expect(tbl.Status().LastGood).To(between(before, after))
		})

		It("keeps the rows it has, records the error and leaves the last good time when a fetch fails", func() {
			src.answer(items("a", "b"), nil)
			tbl.Refresh()
			good := tbl.Status().LastGood

			src.answer(nil, errBoom)
			tbl.Refresh()

			Expect(tbl.Rows()).To(Equal(items("a", "b")), "never a blank table")
			Expect(tbl.Count()).To(Equal(2))
			Expect(tbl.Status().Err).To(MatchError(errBoom))
			Expect(tbl.Status().LastGood).To(BeTemporally("==", good))
			Expect(tbl.Status().Stale()).To(BeTrue())
		})

		It("has no rows and no last good time when the first fetch fails", func() {
			src.answer(items("a"), errBoom)

			tbl.Refresh()

			Expect(tbl.Rows()).To(BeEmpty(), "rows that came with an error are not taken")
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom}))
			Expect(tbl.Status().Loaded()).To(BeFalse())
		})

		It("clears the error with the next fetch that succeeds, and takes its rows", func() {
			src.answer(items("a"), nil)
			tbl.Refresh()
			src.answer(nil, errBoom)
			tbl.Refresh()

			src.answer(items("a", "b", "c"), nil)
			before := time.Now()
			tbl.Refresh()

			Expect(tbl.Rows()).To(Equal(items("a", "b", "c")))
			Expect(tbl.Status().Err).NotTo(HaveOccurred())
			Expect(tbl.Status().LastGood).To(BeTemporally(">=", before))
		})

		It("takes an empty result for what it is: no rows, and nothing wrong", func() {
			src.answer(items("a"), nil)
			tbl.Refresh()

			src.answer(nil, nil)
			tbl.Refresh()

			Expect(tbl.Rows()).To(BeEmpty())
			Expect(tbl.Status().Err).NotTo(HaveOccurred())
		})

		It("bounds the fetch with the fetch timeout, so a dead network ends in an error", func() {
			var (
				deadline time.Time
				bounded  bool
			)
			bound := NewPolled[item](dao.ListFunc[item](func(ctx context.Context) ([]item, error) {
				deadline, bounded = ctx.Deadline()
				return nil, nil
			}), clock, 0, "things")

			before := time.Now()
			bound.Refresh()
			after := time.Now()

			Expect(bounded).To(BeTrue())
			Expect(deadline).To(between(before.Add(watch.DefaultFetchTimeout), after.Add(watch.DefaultFetchTimeout)))
		})

		It("reports every outcome to the health reporter under its source", func() {
			src.answer(items("a"), nil)
			tbl.Refresh()
			src.answer(nil, errBoom)
			tbl.Refresh()
			src.answer(items("a"), nil)
			tbl.Refresh()

			Expect(rec.reports()).To(Equal([]report{{"things", nil}, {"things", errBoom}, {"things", nil}}))
		})

		It("tells the reporter what MapHealth makes of an error, and keeps the error itself as its status", func() {
			missing := errors.New("extension missing")
			tbl.MapHealth(func(err error) error {
				if errors.Is(err, missing) {
					return nil // the server answered; this is not its failure
				}
				return err
			})

			src.answer(nil, missing)
			tbl.Refresh()
			Expect(rec.reports()).To(Equal([]report{{"things", nil}}))
			Expect(tbl.Status().Err).To(MatchError(missing))

			src.answer(nil, errBoom)
			tbl.Refresh()
			Expect(rec.reports()).To(Equal([]report{{"things", nil}, {"things", errBoom}}))
			Expect(tbl.Status().Err).To(MatchError(errBoom))
		})

		It("reports nothing when it was given no source to report under", func() {
			unnamed := NewPolled[item](src, clock, 0, "")
			unnamed.SetHealth(rec)

			unnamed.Refresh()
			src.answer(nil, errBoom)
			unnamed.Refresh()

			Expect(unnamed.Status().Err).To(MatchError(errBoom), "it did fetch")
			Expect(rec.reports()).To(BeEmpty())
		})

		It("reports nothing for rows it is handed through Load: nothing was fetched", func() {
			tbl.Load(items("a"))

			Expect(tbl.Status().Loaded()).To(BeTrue())
			Expect(rec.reports()).To(BeEmpty())
		})

		It("keeps the reporter it has when SetHealth is given none", func() {
			tbl.SetHealth(nil)

			tbl.Refresh()

			Expect(rec.reports()).To(Equal([]report{{"things", nil}}))
		})

		It("fetches without a reporter", func() {
			quiet := NewPolled[item](src, clock, 0, "things")
			src.answer(items("a"), nil)

			quiet.Refresh()

			Expect(quiet.Rows()).To(Equal(items("a")))
		})

		It("is painted from the rows of its last fetch: a paint lists nothing", func() {
			src.answer(items("a"), nil)
			tbl.Refresh()
			src.answer(items("a", "b"), nil)

			data, shown := tbl.Peek(Options[item]{Renderer: plain{}})

			Expect(drawn(data)).To(Equal([]string{"a"}))
			Expect(shown).To(Equal(items("a")))
			Expect(src.listed()).To(Equal(1))
		})

		It("is not fed: Fold changes nothing, and it has no feed", func() {
			src.answer(items("a"), nil)
			tbl.Refresh()
			good := tbl.Status()

			tbl.Fold(watch.Snapshot{At: takenAt})

			Expect(tbl.Rows()).To(Equal(items("a")))
			Expect(tbl.Status()).To(Equal(good))
			Expect(tbl.Feed()).To(BeNil())
		})
	})

	Describe("Watch", func() {
		DescribeTable("takes one ticker from the clock, never faster than its own cadence",
			func(every, period time.Duration) {
				paced := NewPolled[item](src, clock, every, "things")
				Expect(timers.Count()).To(BeZero(), "a table that is not watched has no ticker")

				paced.Watch(onChange)
				DeferCleanup(paced.Stop)

				Expect(timers.Count()).To(Equal(1))
				Expect(timers.Period(0)).To(Equal(period))
			},
			Entry("no cadence of its own: the refresh interval", time.Duration(0), 2*time.Second),
			Entry("a slower cadence of its own: that", 30*time.Second, 30*time.Second),
			Entry("a faster cadence of its own: the refresh interval", time.Second, 2*time.Second),
		)

		It("lists at once, before any tick, and calls changed", func() {
			src.answer(items("a"), nil)

			tbl.Watch(onChange)

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(1))
			Expect(tbl.Rows()).To(Equal(items("a")))
		})

		It("lists at once even while the clock is paused", func() {
			clock.SetPaused(true)

			tbl.Watch(onChange)

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(1))
		})

		It("lists again on every tick, and calls changed once for each round", func() {
			running := gleak.Goroutines()
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())

			src.answer(items("a"), nil)
			timers.Fire(0)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(2))
			Expect(tbl.Rows()).To(Equal(items("a")))

			src.answer(items("a", "b"), nil)
			timers.Fire(0)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(3))
			Expect(tbl.Rows()).To(Equal(items("a", "b")))

			// With the loop gone the count is final.
			tbl.Stop()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
			Expect(changed).NotTo(Receive(), "three rounds, three calls")
		})

		It("calls changed only when the round is over, so that a repaint finds its rows", func() {
			asked, answer := make(chan struct{}, 16), make(chan struct{}, 16)
			slow := NewPolled[item](dao.ListFunc[item](func(context.Context) ([]item, error) {
				asked <- struct{}{}
				<-answer
				return items("a"), nil
			}), clock, 0, "things")
			DeferCleanup(slow.Stop)
			DeferCleanup(func() { close(answer) })
			slow.Watch(onChange)

			Eventually(asked).WithTimeout(wait).Should(Receive())
			Expect(changed).NotTo(Receive(), "the first fetch is still out")
			answer <- struct{}{}
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(slow.Rows()).To(Equal(items("a")))

			timers.Fire(0)
			Eventually(asked).WithTimeout(wait).Should(Receive())
			Expect(changed).NotTo(Receive(), "the fetch of the tick is still out")
			answer <- struct{}{}
			Eventually(changed).WithTimeout(wait).Should(Receive())
		})

		It("can be painted while a fetch is out, from the rows it had", func() {
			asked, answer := make(chan struct{}, 16), make(chan struct{})
			slow := NewPolled[item](dao.ListFunc[item](func(context.Context) ([]item, error) {
				asked <- struct{}{}
				<-answer
				return items("b"), nil
			}), clock, 0, "things")
			slow.Load(items("a"))
			DeferCleanup(slow.Stop)
			DeferCleanup(func() { close(answer) })
			slow.Watch(onChange)
			Eventually(asked).WithTimeout(wait).Should(Receive())

			painted := make(chan []string, 1)
			go func() {
				defer GinkgoRecover()
				data, _ := slow.Peek(Options[item]{Renderer: plain{}})
				painted <- drawn(data)
			}()

			Eventually(painted).WithTimeout(wait).Should(Receive(Equal([]string{"a"})))
		})

		It("calls changed after a round that failed, too: what the table shows is different", func() {
			src.answer(nil, errBoom)
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive(), "the first fetch failed")
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom}))

			src.answer(items("a"), nil)
			timers.Fire(0)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(tbl.Status().Err).NotTo(HaveOccurred())

			src.answer(nil, errBoom)
			timers.Fire(0)
			Eventually(changed).WithTimeout(wait).Should(Receive(), "a later fetch failed")
			Expect(tbl.Status().Stale()).To(BeTrue())
			Expect(tbl.Rows()).To(Equal(items("a")))
			Expect(rec.reports()).To(Equal([]report{{"things", errBoom}, {"things", nil}, {"things", errBoom}}))
		})

		It("leaves pause to the clock: no fetch on the ticks it drops, one on a one-shot refresh", func() {
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())

			clock.SetPaused(true)
			timers.FirePaused(0)
			clock.Refresh()

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(2), "the first fetch and the one-shot")
		})

		It("replaces the first loop when watched a second time", func() {
			running := gleak.Goroutines()
			onFirst, first := notify()
			onSecond, second := notify()
			tbl.Watch(onFirst)
			Eventually(first).WithTimeout(wait).Should(Receive())

			tbl.Watch(onSecond)
			Eventually(second).WithTimeout(wait).Should(Receive(), "the second loop lists at once")
			Expect(timers.Count()).To(Equal(2))
			Expect(src.listed()).To(Equal(2))

			clock.Refresh()
			Eventually(second).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(3), "one fetch for one refresh")
			Expect(first).NotTo(Receive())

			tbl.Stop()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running), "neither loop is left")
		})

		It("starts over when watched again after Stop: a fetch at once, on a ticker of its own", func() {
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			tbl.Stop()

			tbl.Watch(onChange)

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(2))
			Expect(timers.Count()).To(Equal(2))

			timers.Fire(1)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(src.listed()).To(Equal(3))
		})

		It("ends the loop on Stop: nothing lists after it", func() {
			running := gleak.Goroutines()
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())

			tbl.Stop()

			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
			clock.Refresh()
			Expect(src.listed()).To(Equal(1))
			Expect(changed).NotTo(Receive())
		})

		It("does not wait in Stop for a fetch in flight", func() {
			running := gleak.Goroutines()
			asked, answer := make(chan struct{}, 16), make(chan struct{})
			release := sync.OnceFunc(func() { close(answer) })
			DeferCleanup(release)
			slow := NewPolled[item](dao.ListFunc[item](func(context.Context) ([]item, error) {
				asked <- struct{}{}
				<-answer
				return nil, nil
			}), clock, 0, "things")
			DeferCleanup(slow.Stop)
			slow.Watch(onChange)
			Eventually(asked).WithTimeout(wait).Should(Receive())

			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				slow.Stop()
			}()
			Eventually(stopped).WithTimeout(wait).Should(BeClosed())

			release()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running), "the loop ends once the fetch returns")
		})

		It("takes a second Stop for nothing to do", func() {
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())

			tbl.Stop()

			Expect(tbl.Stop).NotTo(Panic())
		})
	})
})

var _ = Describe("a fed Table", func() {
	var (
		feed     *stubFeed
		src      *folder
		rec      *reporter
		tbl      *Table[item]
		onChange func()
		changed  chan struct{}
	)

	BeforeEach(func() {
		stopsWhatItStarts()
		feed, src, rec = newStubFeed(), &folder{}, &reporter{}
		onChange, changed = notify()
		tbl = NewFed[item](src, feed)
		tbl.SetHealth(rec)
		DeferCleanup(tbl.Stop)
	})

	Describe("Fold", func() {
		It("takes the rows and the ended rows the dao reads out of the snapshot", func() {
			src.answer(items("a", "b"), items("x"), nil)

			tbl.Fold(watch.Snapshot{At: takenAt})

			Expect(tbl.Rows()).To(Equal(items("a", "b")))
			Expect(tbl.History()).To(Equal(items("x")))
			Expect(tbl.Count()).To(Equal(2))
			Expect(src.folded()).To(Equal([]time.Time{takenAt}))
		})

		It("stamps the status with the time the snapshot was taken", func() {
			tbl.Fold(watch.Snapshot{At: takenAt})

			Expect(tbl.Status()).To(Equal(model1.Status{LastGood: takenAt}))
		})

		It("stamps the status with the time of the fold when the snapshot carries none", func() {
			before := time.Now()
			tbl.Fold(watch.Snapshot{})
			after := time.Now()

			Expect(tbl.Status().Err).NotTo(HaveOccurred())
			Expect(tbl.Status().LastGood).To(between(before, after))
		})

		It("keeps rows and ended rows, and records the error, when the snapshot's fetch failed", func() {
			src.answer(items("a", "b"), items("x"), nil)
			tbl.Fold(watch.Snapshot{At: takenAt})

			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt.Add(time.Minute)})

			Expect(tbl.Rows()).To(Equal(items("a", "b")), "never a blank table")
			Expect(tbl.History()).To(Equal(items("x")))
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom, LastGood: takenAt}))
		})

		It("has no rows and no last good time when the first snapshot's fetch failed", func() {
			src.answer(items("a"), items("x"), errBoom)

			tbl.Fold(watch.Snapshot{At: takenAt})

			Expect(tbl.Rows()).To(BeEmpty(), "rows that came with an error are not taken")
			Expect(tbl.History()).To(BeEmpty())
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom}))
		})

		It("clears the error with the next good snapshot, and takes its rows", func() {
			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt})

			src.answer(items("a"), items("x", "y"), nil)
			tbl.Fold(watch.Snapshot{At: takenAt.Add(time.Minute)})

			Expect(tbl.Rows()).To(Equal(items("a")))
			Expect(tbl.History()).To(Equal(items("x", "y")))
			Expect(tbl.Status()).To(Equal(model1.Status{LastGood: takenAt.Add(time.Minute)}))
		})

		It("reports nothing to the health reporter: the poller that fetched the snapshot has", func() {
			tbl.Fold(watch.Snapshot{At: takenAt})
			src.answer(nil, nil, errBoom)
			tbl.Fold(watch.Snapshot{At: takenAt.Add(time.Minute)})

			Expect(rec.reports()).To(BeEmpty())
		})

		It("is not polled: Refresh changes nothing", func() {
			src.answer(items("a"), nil, nil)
			tbl.Fold(watch.Snapshot{At: takenAt})

			tbl.Refresh()

			Expect(tbl.Rows()).To(Equal(items("a")))
			Expect(tbl.Status()).To(Equal(model1.Status{LastGood: takenAt}))
			Expect(rec.reports()).To(BeEmpty())
		})
	})

	Describe("Watch", func() {
		It("subscribes to its feed", func() {
			Expect(tbl.Feed()).To(BeIdenticalTo(feed))
			Expect(feed.subscribed()).To(BeZero(), "a table that is not watched is not subscribed")

			tbl.Watch(onChange)

			Expect(feed.subscribed()).To(Equal(1))
		})

		It("folds each snapshot the feed delivers, and calls changed once for each", func() {
			running := gleak.Goroutines()
			tbl.Watch(onChange)

			src.answer(items("a"), nil, nil)
			feed.hub.Publish(watch.Snapshot{At: takenAt})
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(tbl.Rows()).To(Equal(items("a")))

			src.answer(items("a", "b"), items("x"), nil)
			feed.hub.Publish(watch.Snapshot{At: takenAt.Add(time.Second)})
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(tbl.Rows()).To(Equal(items("a", "b")))
			Expect(tbl.History()).To(Equal(items("x")))
			Expect(tbl.Status()).To(Equal(model1.Status{LastGood: takenAt.Add(time.Second)}))

			Expect(src.folded()).To(Equal([]time.Time{takenAt, takenAt.Add(time.Second)}))

			// With the loop gone the count is final.
			tbl.Stop()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
			Expect(changed).NotTo(Receive(), "two snapshots, two calls")
		})

		It("calls changed only when the snapshot is folded in, so that a repaint finds its rows", func() {
			asked, answer := make(chan struct{}, 16), make(chan struct{}, 16)
			slow := NewFed[item](foldFunc(func(watch.Snapshot) ([]item, []item, error) {
				asked <- struct{}{}
				<-answer
				return items("a"), nil, nil
			}), feed)
			DeferCleanup(slow.Stop)
			DeferCleanup(func() { close(answer) })
			slow.Watch(onChange)

			feed.hub.Publish(watch.Snapshot{At: takenAt})
			Eventually(asked).WithTimeout(wait).Should(Receive())
			Expect(changed).NotTo(Receive(), "the fold is still going")
			answer <- struct{}{}
			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(slow.Rows()).To(Equal(items("a")))
		})

		It("folds the snapshot the feed already has when it subscribes", func() {
			src.answer(items("a"), nil, nil)
			feed.hub.Publish(watch.Snapshot{At: takenAt})

			tbl.Watch(onChange)

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(tbl.Rows()).To(Equal(items("a")))
		})

		It("calls changed for a snapshot whose fetch failed, too: what the table shows is different", func() {
			tbl.Watch(onChange)
			src.answer(nil, nil, errBoom)

			feed.hub.Publish(watch.Snapshot{At: takenAt})

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(tbl.Status()).To(Equal(model1.Status{Err: errBoom}))
		})

		It("unsubscribes and ends the loop on Stop: no snapshot is folded after it", func() {
			running := gleak.Goroutines()
			tbl.Watch(onChange)

			tbl.Stop()

			Eventually(feed.left).WithTimeout(wait).Should(Receive())
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
			feed.hub.Publish(watch.Snapshot{At: takenAt})
			Expect(src.folded()).To(BeEmpty())
			Expect(changed).NotTo(Receive())
		})

		It("ends the loop when the feed closes its channel, without calling changed", func() {
			running := gleak.Goroutines()
			tbl.Watch(onChange)

			feed.hub.Close()

			Eventually(feed.left).WithTimeout(wait).Should(Receive(), "the loop let go of the feed")
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
			Expect(src.folded()).To(BeEmpty(), "a closed channel is not a snapshot")
			Expect(changed).NotTo(Receive())
			Expect(tbl.Stop).NotTo(Panic(), "stopping it afterwards is still fine")
		})

		It("replaces the first subscription when watched a second time", func() {
			running := gleak.Goroutines()
			onFirst, first := notify()
			onSecond, second := notify()
			tbl.Watch(onFirst)

			tbl.Watch(onSecond)

			Expect(feed.subscribed()).To(Equal(2))
			Eventually(feed.left).WithTimeout(wait).Should(Receive(), "the first subscription is given up")

			feed.hub.Publish(watch.Snapshot{At: takenAt})
			Eventually(second).WithTimeout(wait).Should(Receive())
			Expect(src.folded()).To(HaveLen(1), "folded once, by the second loop")
			Expect(first).NotTo(Receive())

			tbl.Stop()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running), "neither loop is left")
		})

		It("subscribes afresh when watched again after Stop, and folds the snapshot the feed hands it once more", func() {
			src.answer(items("a"), nil, nil)
			feed.hub.Publish(watch.Snapshot{At: takenAt})
			tbl.Watch(onChange)
			Eventually(changed).WithTimeout(wait).Should(Receive())
			tbl.Stop()
			Eventually(feed.left).WithTimeout(wait).Should(Receive())

			tbl.Watch(onChange)

			Eventually(changed).WithTimeout(wait).Should(Receive())
			Expect(feed.subscribed()).To(Equal(2))
			Expect(src.folded()).To(Equal([]time.Time{takenAt, takenAt}), "a feed starts each subscriber with its latest snapshot")
		})

		It("does not wait in Stop for a changed callback that has not returned", func() {
			running := gleak.Goroutines()
			called, done := make(chan struct{}, 16), make(chan struct{})
			release := sync.OnceFunc(func() { close(done) })
			DeferCleanup(release)
			tbl.Watch(func() {
				called <- struct{}{}
				<-done
			})
			feed.hub.Publish(watch.Snapshot{At: takenAt})
			Eventually(called).WithTimeout(wait).Should(Receive())

			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tbl.Stop()
			}()
			Eventually(stopped).WithTimeout(wait).Should(BeClosed())

			release()
			Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running), "the loop ends once the callback returns")
		})

		It("takes a second Stop for nothing to do", func() {
			tbl.Watch(onChange)

			tbl.Stop()

			Expect(tbl.Stop).NotTo(Panic())
		})
	})
})

var _ = Describe("a live Table", func() {
	var (
		clock    *watch.Refresher
		timers   *watchtest.Timers
		src      *source
		rec      *reporter
		tbl      *Table[item]
		onChange func()
		changed  chan struct{}
	)

	BeforeEach(func() {
		stopsWhatItStarts()
		clock, timers = watchtest.New(2 * time.Second)
		src, rec = &source{}, &reporter{}
		onChange, changed = notify()
		tbl = NewLive[item](src, clock)
		tbl.SetHealth(rec)
		DeferCleanup(tbl.Stop)
	})

	It("lists its rows each time it is peeked, so a paint is never older than the state", func() {
		src.answer(items("a"), nil)
		data, shown := tbl.Peek(Options[item]{Renderer: plain{}})
		Expect(drawn(data)).To(Equal([]string{"a"}))
		Expect(shown).To(Equal(items("a")))
		Expect(src.listed()).To(Equal(1))

		src.answer(items("a", "b"), nil)
		data, shown = tbl.Peek(Options[item]{Renderer: plain{}})
		Expect(drawn(data)).To(Equal([]string{"a", "b"}))
		Expect(shown).To(Equal(items("a", "b")))
		Expect(src.listed()).To(Equal(2))
	})

	It("calls changed at once and on every tick, and never lists in the background", func() {
		tbl.Watch(onChange)
		Expect(timers.Count()).To(Equal(1))
		Expect(timers.Period(0)).To(Equal(2*time.Second), "the refresh interval")
		Eventually(changed).WithTimeout(wait).Should(Receive(), "at once")

		timers.Fire(0)
		Eventually(changed).WithTimeout(wait).Should(Receive(), "on a tick")
		timers.Fire(0)
		Eventually(changed).WithTimeout(wait).Should(Receive(), "on the next tick")

		Expect(src.listed()).To(BeZero())
	})

	It("has no fetch to report or to fail: no health report, and a status that stays as it was", func() {
		tbl.Watch(onChange)
		Eventually(changed).WithTimeout(wait).Should(Receive())
		timers.Fire(0)
		Eventually(changed).WithTimeout(wait).Should(Receive())
		data, _ := tbl.Peek(Options[item]{Renderer: plain{}})

		Expect(rec.reports()).To(BeEmpty())
		Expect(data.Status).To(BeZero())
		Expect(tbl.Status()).To(BeZero())
		Expect(tbl.Feed()).To(BeNil())
	})

	It("ends the loop on Stop: changed is not called after it", func() {
		running := gleak.Goroutines()
		tbl.Watch(onChange)
		Eventually(changed).WithTimeout(wait).Should(Receive())

		tbl.Stop()

		Eventually(gleak.Goroutines).WithTimeout(wait).ShouldNot(gleak.HaveLeaked(running))
		clock.Refresh()
		Expect(changed).NotTo(Receive())
		Expect(tbl.Stop).NotTo(Panic(), "a second Stop has nothing to do")
	})
})

var _ = DescribeTable("Stop on a Table that was never watched does nothing",
	func(build func() *Table[item]) {
		tbl := build()

		Expect(tbl.Stop).NotTo(Panic())
		Expect(tbl.Stop).NotTo(Panic())
	},
	Entry("polled", func() *Table[item] {
		clock, _ := watchtest.New(2 * time.Second)
		return NewPolled[item](&source{}, clock, 0, "things")
	}),
	Entry("fed", func() *Table[item] { return NewFed[item](&folder{}, newStubFeed()) }),
	Entry("live", func() *Table[item] {
		clock, _ := watchtest.New(2 * time.Second)
		return NewLive[item](&source{}, clock)
	}),
	Entry("built without a clock or a feed, as a view's own specs build one", func() *Table[item] {
		return NewPolled[item](&source{}, nil, 0, "things")
	}),
)
