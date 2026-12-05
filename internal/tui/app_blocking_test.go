package tui

import (
	"context"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// hubFeed is a snapshot.Feed over a Hub the spec publishes into.
type hubFeed struct{ snapshot.Hub }

func (*hubFeed) Refresh() {}

func lockRow(blocker, blocked int) db.Lock {
	return db.Lock{BlockingPID: blocker, BlockedPID: blocked, LockType: "transactionid", Mode: "ShareLock", WaitDuration: time.Second}
}

func blockingSnap() snapshot.Snapshot {
	mk := func(pid int, state string) db.Query {
		return db.Query{ResourceBase: db.ResourceBase{PID: pid, User: "u", State: state, BackendStart: time.Unix(int64(pid), 0)}, QueryText: "select 1"}
	}
	return snapshot.Snapshot{
		At:      time.Now(),
		Locks:   []db.Lock{lockRow(100, 200), lockRow(200, 300), lockRow(900, 901)},
		Queries: []db.Query{mk(100, "idle in transaction"), mk(200, "active"), mk(300, "active"), mk(900, "active"), mk(901, "active")},
	}
}

var _ = Describe("blocking view in the app", func() {
	var (
		a  *App
		bv *views.Blocking
	)

	BeforeEach(func() {
		a = NewApp(testSession("test", "", "tester", false), nil)
		bv = a.viewMap["blocking"].(*views.Blocking)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	DescribeTable("the : prompt opens it by name and alias",
		func(in string) {
			runCommand(a, in)
			Expect(a.activeView).To(Equal("blocking"))
			Expect(a.pages.HasPage("blocking")).To(BeTrue())
		},
		Entry("blocking", "blocking"),
		Entry("tree", "tree"),
		Entry("blockers", "blockers"),
		Entry("prefix", "block"),
	)

	It("does not steal the locks command", func() {
		runCommand(a, "locks")
		Expect(a.activeView).To(Equal("locks"))
		runCommand(a, "lock")
		Expect(a.activeView).To(Equal("locks"))
	})

	It("sits next to locks in the tab bar and is documented in help", func() {
		bar := a.tabBar.GetText(true)
		Expect(strings.Index(bar, "blocking")).To(BeNumerically(">", strings.Index(bar, "locks")))
		text := strings.Join(helpLines(), "\n")
		for _, want := range []string{":blocking", ":tree", "Blocking View"} {
			Expect(text).To(ContainSubstring(want))
		}
	})

	It("offers no cancel or terminate key", func() {
		a.switchView("blocking")
		Expect(statusText(a)).NotTo(ContainSubstring("terminate"))
		Expect(statusText(a)).NotTo(ContainSubstring("cancel"))
	})

	It("drills into the lock for a waiter and the query for a root, and Esc returns to the tree", func() {
		a.switchView("blocking")
		bv.Load(blockingSnap())

		bv.Table().Select(2, 0) // 200, waiting on 100
		enter(bv.Table())
		Expect(a.activeView).To(Equal("lock-detail"))
		a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		Expect(a.activeView).To(Equal("blocking"))

		bv.Table().Select(1, 0) // 100, the root
		enter(bv.Table())
		Expect(a.activeView).To(Equal("query-detail"))
		a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		Expect(a.activeView).To(Equal("blocking"))
	})

	It("opens the transaction for a root the transactions snapshot knows", func() {
		a.switchView("blocking")
		s := blockingSnap()
		s.Transactions = []db.Transaction{{ResourceBase: db.ResourceBase{PID: 100, State: "idle in transaction"}, XactDuration: time.Minute}}
		bv.Load(s)
		bv.Table().Select(1, 0)
		enter(bv.Table())
		Expect(a.activeView).To(Equal("txn-detail"))
	})

	It("does nothing on Enter for a prepared transaction, which has no session to open", func() {
		a.switchView("blocking")
		bv.Load(snapshot.Snapshot{At: time.Now(), Locks: []db.Lock{lockRow(0, 5)}})
		bv.Table().Select(1, 0)
		enter(bv.Table())
		Expect(a.activeView).To(Equal("blocking"))
	})

	Describe("header", func() {
		var feed *hubFeed

		BeforeEach(func() {
			feed = &hubFeed{}
			a.display = refresh.NewDisplay(feed, a.refresher)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); a.display.Run(ctx) }()
			DeferCleanup(func() { cancel(); <-done })
		})

		headerText := func() string {
			a.updateHeader()
			return a.header.GetText(true)
		}

		It("counts the sessions waiting on a lock, and says nothing when none are", func() {
			Expect(headerText()).NotTo(ContainSubstring("blocked"))

			feed.Publish(blockingSnap())
			Eventually(func() string { return headerText() }).Should(ContainSubstring("3 blocked"))

			feed.Publish(snapshot.Snapshot{At: time.Now()})
			Eventually(func() string { return headerText() }).ShouldNot(ContainSubstring("blocked"))
		})

		It("does not claim zero blocked when the locks fetch failed", func() {
			feed.Publish(snapshot.Snapshot{At: time.Now(), LocksErr: context.DeadlineExceeded})
			Eventually(func() bool { _, ok := a.display.Latest(); return ok }).Should(BeTrue())
			Expect(headerText()).NotTo(ContainSubstring("blocked"))
		})
	})
})
