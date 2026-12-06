package views

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/refresh/refreshtest"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// stubFeed is a snapshot.Feed whose snapshots the spec publishes by hand.
// Refresh publishes next, if set, so the Display's one-shot path is exercised.
type stubFeed struct {
	hub  snapshot.Hub
	mu   sync.Mutex
	next *snapshot.Snapshot
}

func (f *stubFeed) Subscribe() (<-chan snapshot.Snapshot, func()) { return f.hub.Subscribe() }
func (f *stubFeed) Latest() (snapshot.Snapshot, bool)             { return f.hub.Latest() }
func (f *stubFeed) Refresh() {
	f.mu.Lock()
	next := f.next
	f.mu.Unlock()
	if next != nil {
		f.hub.Publish(*next)
	}
}

func blk(blocker, blocked, waitSec int) db.Lock {
	return db.Lock{
		BlockingPID: blocker, BlockedPID: blocked,
		LockType: "transactionid", Mode: "ShareLock",
		WaitDuration: time.Duration(waitSec) * time.Second,
	}
}

func actor(pid int, user, state, query string) db.Query {
	return db.Query{
		ResourceBase: db.ResourceBase{PID: pid, User: user, State: state, BackendStart: time.Unix(1000+int64(pid), 0)},
		QueryText:    query,
	}
}

// chain is 100 (idle in transaction) <- 200 <- 300.
func chainSnap() snapshot.Snapshot {
	return snapshot.Snapshot{
		At:    time.Now(),
		Locks: []db.Lock{blk(100, 200, 10), blk(200, 300, 30)},
		Queries: []db.Query{
			actor(100, "alice", "idle in transaction", "update accounts set b = 1"),
			actor(200, "bob", "active", "update accounts set b = 2"),
			actor(300, "carol", "active", "update accounts set b = 3"),
		},
		Transactions: []db.Transaction{{ResourceBase: db.ResourceBase{PID: 100}, XactDuration: 90 * time.Second}},
	}
}

func treeCol(t *tview.Table) []string {
	var out []string
	for r := 1; r < t.GetRowCount(); r++ {
		out = append(out, t.GetCell(r, 0).Text)
	}
	return out
}

func rowText(t *tview.Table, row int) string {
	var parts []string
	for c := 0; c < t.GetColumnCount(); c++ {
		parts = append(parts, t.GetCell(row, c).Text)
	}
	return strings.Join(parts, " | ")
}

var _ = Describe("Blocking view", func() {
	var v *Blocking

	show := func(s snapshot.Snapshot) {
		v.update(s)
		v.render()
	}
	selectedPID := func() int {
		GinkgoHelper()
		t, ok := v.Selected()
		Expect(ok).To(BeTrue())
		return t.Node.PID
	}

	BeforeEach(func() { v = NewBlockingView(&stubFeed{}) })

	Describe("render", func() {
		It("draws the chain with tree glyphs and a highlighted root", func() {
			show(chainSnap())
			Expect(treeCol(v.table)).To(Equal([]string{"100", "└─ 200", "   └─ 300"}))
			Expect(v.ItemCount()).To(Equal(1))

			root := rowText(v.table, 1)
			Expect(root).To(ContainSubstring("alice"))
			Expect(root).To(ContainSubstring("idle in transaction"))
			Expect(root).To(ContainSubstring("1m30s"), "transaction age")
			Expect(root).To(ContainSubstring("blocks 2, longest wait 30.0s"))
			Expect(root).To(ContainSubstring("IDLE IN TXN"))
			Expect(fg(v.table.GetCell(1, 0))).To(Equal(theme.ColorRed), "idle-in-transaction roots stand out")

			waiter := rowText(v.table, 2)
			Expect(waiter).To(ContainSubstring("10.0s"))
			Expect(waiter).To(ContainSubstring("waits transactionid ShareLock"))
			Expect(fg(v.table.GetCell(2, 0))).To(Equal(theme.ColorFg))
		})

		It("draws fan-out with branch and corner glyphs, and nested continuation bars", func() {
			s := chainSnap()
			s.Locks = []db.Lock{blk(100, 200, 5), blk(100, 300, 4), blk(200, 400, 3), blk(100, 500, 1)}
			show(s)
			Expect(treeCol(v.table)).To(Equal([]string{"100", "├─ 200", "│  └─ 400", "├─ 300", "└─ 500"}))
		})

		It("colors a non-idle root as a warning, not an alarm", func() {
			s := chainSnap()
			s.Queries[0].State = "active"
			show(s)
			Expect(fg(v.table.GetCell(1, 0))).To(Equal(theme.ColorYellow))
			Expect(rowText(v.table, 1)).NotTo(ContainSubstring("IDLE IN TXN"))
		})

		It("marks a multi-blocker session where it repeats, and a cycle", func() {
			s := chainSnap()
			s.Locks = []db.Lock{blk(100, 300, 5), blk(200, 300, 5)}
			show(s)
			Expect(treeCol(v.table)).To(Equal([]string{"100", "└─ 300", "200", "└─ 300"}))
			Expect(rowText(v.table, 4)).To(ContainSubstring("also blocked by another session"))

			s.Locks = []db.Lock{blk(100, 200, 5), blk(200, 100, 5)}
			show(s)
			Expect(rowText(v.table, 1)).To(ContainSubstring("CYCLE"))
		})

		It("shows a prepared transaction and a blocker missing from the snapshot", func() {
			s := snapshot.Snapshot{At: time.Now(), Locks: []db.Lock{blk(0, 7, 5), blk(55, 8, 5)}}
			show(s)
			text := strings.Join(treeCol(v.table), ";")
			Expect(text).To(ContainSubstring("prepared xact"))
			Expect(rowText(v.table, 1)).To(ContainSubstring("PREPARED TRANSACTION"))
			Expect(text).To(ContainSubstring("55"))
			Expect(rowText(v.table, 3)).To(ContainSubstring("?"), "unknown state, not blank")
		})

		It("does not let statement text inject tview color tags", func() {
			s := chainSnap()
			s.Queries[0].QueryText = "select a[red] from t"
			show(s)
			Expect(rowText(v.table, 1)).To(ContainSubstring("a[red[]"))
		})
	})

	Describe("empty and failing", func() {
		It("says No blocking for a healthy server with no waiters, without alarm marks", func() {
			show(snapshot.Snapshot{At: time.Now()})
			Expect(firstRowText(v.table)).To(Equal("No blocking"))
			Expect(v.table.GetTitle()).To(BeEmpty())
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorBorder))
			Expect(v.ItemCount()).To(BeZero())
			Expect(v.table.GetCell(1, 0).NotSelectable).To(BeTrue())
		})

		It("shows the failure, not No blocking, when the first locks fetch fails", func() {
			show(snapshot.Snapshot{LocksErr: io.ErrUnexpectedEOF})
			Expect(firstRowText(v.table)).To(ContainSubstring("Cannot load"))
			Expect(firstRowText(v.table)).NotTo(ContainSubstring("No blocking"))
			Expect(v.table.GetTitle()).To(ContainSubstring("ERROR"))
			Expect(v.table.GetBorderColor()).To(Equal(theme.ColorRed))
		})

		It("keeps the last good tree, marked stale, through a failed fetch and clears on recovery", func() {
			show(chainSnap())
			show(snapshot.Snapshot{LocksErr: io.ErrUnexpectedEOF})
			Expect(treeCol(v.table)).To(Equal([]string{"100", "└─ 200", "   └─ 300"}))
			Expect(v.table.GetTitle()).To(And(ContainSubstring("STALE"), ContainSubstring("last good")))

			show(chainSnap())
			Expect(v.table.GetTitle()).To(BeEmpty())
			show(snapshot.Snapshot{At: time.Now()})
			Expect(firstRowText(v.table)).To(Equal("No blocking"))
		})

		It("keeps identity from the previous queries snapshot when only that fetch failed", func() {
			show(chainSnap())
			s := chainSnap()
			s.Queries, s.QueriesErr = nil, errors.New("boom")
			show(s)
			Expect(rowText(v.table, 1)).To(ContainSubstring("alice"))
			Expect(v.table.GetTitle()).To(BeEmpty(), "the tree itself is fresh")
		})
	})

	Describe("selection", func() {
		It("stays on the same session across a refresh that moves its row", func() {
			show(chainSnap())
			v.table.Select(3, 0)
			Expect(selectedPID()).To(Equal(300))

			s := chainSnap()
			s.Locks = append([]db.Lock{blk(900, 901, 1), blk(900, 902, 1), blk(900, 903, 1)}, s.Locks...)
			s.Queries = append(s.Queries, actor(900, "x", "active", ""), actor(901, "x", "active", ""), actor(902, "x", "active", ""), actor(903, "x", "active", ""))
			show(s)
			Expect(selectedPID()).To(Equal(300))
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(7), "the 900 tree sorts first, so 300 moved down")
		})

		It("follows a session when its blocker commits and it becomes the root", func() {
			show(chainSnap())
			v.table.Select(3, 0)

			s := chainSnap()
			s.Locks = []db.Lock{blk(200, 300, 30)}
			show(s)
			Expect(treeCol(v.table)).To(Equal([]string{"200", "└─ 300"}))
			Expect(selectedPID()).To(Equal(300))

			v.table.Select(1, 0)
			s2 := chainSnap()
			s2.Locks = []db.Lock{blk(100, 200, 10), blk(200, 300, 30)}
			show(s2)
			Expect(selectedPID()).To(Equal(200), "and back when the chain re-forms")
		})

		It("falls back to the row position when the selected session is gone", func() {
			show(chainSnap())
			v.table.Select(3, 0)
			s := chainSnap()
			s.Locks = []db.Lock{blk(100, 200, 10)}
			show(s)
			Expect(v.table.GetRowCount()).To(Equal(3))
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(2), "the last row, not row 3 that no longer exists")
		})

		It("keeps a repeated session's own occurrence selected", func() {
			s := chainSnap()
			s.Locks = []db.Lock{blk(100, 300, 5), blk(200, 300, 5)}
			show(s)
			v.table.Select(4, 0) // 300 under 200
			show(s)
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(4))
		})
	})

	Describe("filter", func() {
		BeforeEach(func() {
			s := chainSnap()
			s.Locks = append(s.Locks, blk(700, 701, 1))
			s.Queries = append(s.Queries, actor(700, "dave", "idle in transaction", "select 1"), actor(701, "erin", "active", "select 2"))
			show(s)
			Expect(treeCol(v.table)).To(HaveLen(5))
		})

		It("keeps a matching session and every ancestor, and drops unrelated trees", func() {
			v.SetFilter("carol")
			Expect(treeCol(v.table)).To(Equal([]string{"100", "└─ 200", "   └─ 300"}))
		})

		It("keeps only the path to a mid-tree match, not its siblings", func() {
			v.SetFilter("bob")
			Expect(treeCol(v.table)).To(Equal([]string{"100", "└─ 200"}), "ancestors are kept; descendants of a match are not")
		})

		It("matches a root without dragging in its subtree", func() {
			v.SetFilter("dave")
			Expect(treeCol(v.table)).To(Equal([]string{"700"}))
		})

		It("matches on PID and says so when nothing matches", func() {
			v.SetFilter("701")
			Expect(treeCol(v.table)).To(Equal([]string{"700", "└─ 701"}))
			v.SetFilter("nothing-like-this")
			Expect(firstRowText(v.table)).To(ContainSubstring("match the filter"))
			Expect(firstRowText(v.table)).NotTo(Equal("No blocking"))
		})

		It("restores the full tree when cleared and keeps the selected session", func() {
			v.SetFilter("carol")
			v.table.Select(3, 0)
			v.SetFilter("")
			Expect(treeCol(v.table)).To(HaveLen(5))
			Expect(selectedPID()).To(Equal(300))
		})
	})

	Describe("Enter", func() {
		It("hands the selected session, with its query and transaction, to the callback", func() {
			show(chainSnap())
			var got []BlockingTarget
			v.SetOnSelect(func(t BlockingTarget) { got = append(got, t) })

			v.table.Select(1, 0)
			enterOn(v.table)
			v.table.Select(2, 0)
			enterOn(v.table)

			Expect(got).To(HaveLen(2))
			Expect(got[0].Node.PID).To(Equal(100))
			Expect(got[0].Node.Link).To(BeNil())
			Expect(got[0].Txn).NotTo(BeNil())
			Expect(got[0].Query.QueryText).To(Equal("update accounts set b = 1"))
			Expect(got[1].Node.PID).To(Equal(200))
			Expect(got[1].Node.Link).NotTo(BeNil(), "a waiter carries the lock row that holds it")
			Expect(got[1].Txn).To(BeNil())
		})

		It("does nothing on an empty tree", func() {
			show(snapshot.Snapshot{At: time.Now()})
			called := false
			v.SetOnSelect(func(BlockingTarget) { called = true })
			enterOn(v.table)
			Expect(called).To(BeFalse())
		})

		It("has no cancel or terminate key", func() {
			show(chainSnap())
			Expect(v.table.GetInputCapture()).To(BeNil())
		})
	})
})

// fg is the text color of a cell, wherever tview keeps it.
func fg(c *tview.TableCell) tcell.Color {
	if c.Style != tcell.StyleDefault {
		fgc, _, _ := c.Style.Decompose()
		return fgc
	}
	return c.Color
}

func enterOn(t *tview.Table) {
	t.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
}

// The view follows the display feed: it paints what the Display admits and
// freezes with it while paused, and a second Start does not leak a subscriber.
var _ = Describe("Blocking view on the display feed", func() {
	var (
		feed *stubFeed
		r    *refresh.Refresher
		v    *Blocking
		app  *tview.Application
	)
	const wait = 2 * time.Second

	text := func() string {
		var out string
		done := make(chan struct{})
		app.QueueUpdate(func() { out = strings.Join(treeCol(v.table), ";"); close(done) })
		Eventually(done).WithTimeout(wait).Should(BeClosed())
		return out
	}

	BeforeEach(func() {
		feed = &stubFeed{}
		r, _ = refreshtest.New(time.Hour)
		d := refresh.NewDisplay(feed, r)
		ctx, cancel := context.WithCancel(context.Background())
		dispDone := make(chan struct{})
		go func() { defer close(dispDone); d.Run(ctx) }()

		v = NewBlockingView(d)
		app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		app.SetRoot(v.Table(), true)
		appDone := make(chan struct{})
		go func() { defer close(appDone); _ = app.Run() }()
		DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone; cancel(); <-dispDone })
	})

	publish := func(s snapshot.Snapshot) {
		// The Display subscribes inside Run; wait for it before publishing.
		Eventually(func() bool { feed.hub.Publish(s); _, ok := feed.hub.Latest(); return ok }).Should(BeTrue())
	}

	It("paints published snapshots and freezes while paused until a one-shot refresh", func() {
		v.Start(app)
		publish(chainSnap())
		Eventually(text).WithTimeout(wait).Should(Equal("100;└─ 200;   └─ 300"))

		r.SetPaused(true)
		short := chainSnap()
		short.Locks = short.Locks[:1]
		feed.hub.Publish(short)
		Consistently(text, 200*time.Millisecond).Should(Equal("100;└─ 200;   └─ 300"))

		feed.mu.Lock()
		feed.next = &short
		feed.mu.Unlock()
		r.Refresh()
		Eventually(text).WithTimeout(wait).Should(Equal("100;└─ 200"))
	})

	It("a second Start replaces the first subscription and Stop is idempotent", func() {
		v.Start(app)
		v.Start(app)
		publish(chainSnap())
		Eventually(text).WithTimeout(wait).Should(Equal("100;└─ 200;   └─ 300"))
		v.Stop()
		v.Stop()
		Expect(v.done).To(BeNil())
	})
})
