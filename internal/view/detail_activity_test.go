package view

import (
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

var _ = Describe("activity pane lock rows", func() {
	var (
		app    *tview.Application
		feed   *stubFeed
		table  *tview.Table
		opened []string
		nav    Navigator
	)

	shown := actor(100, "alice", "active", "update accounts set b = 1")
	other := actor(200, "bob", "active", "update accounts set b = 2")
	reused := other
	reused.BackendStart = other.BackendStart.Add(time.Hour)
	reused.QueryText = "select 'a different session'"

	lockRows := func(locks []client.Lock, queries []client.Query) map[int]activityItem {
		feed.hub.Publish(watch.Snapshot{At: time.Now(), Locks: locks, Queries: queries})
		items := renderActivityTable(table, shown.ID(), feed, nil)
		// The app's event loop never runs here, so a detail view that received a
		// replayed snapshot would block in QueueUpdateDraw. A closed hub still
		// answers Latest but hands new subscribers a closed channel.
		feed.hub.Close()
		lock := map[int]activityItem{}
		for row, it := range items {
			if it.kind == actLockPID {
				lock[row] = it
			}
		}
		Expect(lock).To(HaveLen(1))
		return lock
	}

	selectLockRow := func(items map[int]activityItem) {
		for row := range items {
			handleActivitySelect(row, items, shown.ID(), table, nil, feed, app, nil, nil, nav, nil)
		}
	}

	BeforeEach(func() {
		app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		feed = &stubFeed{}
		table = tview.NewTable()
		opened = nil
		nav = func(_ string, p tview.Primitive) {
			d := p.(*DetailView)
			DeferCleanup(d.Stop)
			sql, err := d.CopyPayload(false)
			Expect(err).NotTo(HaveOccurred())
			opened = append(opened, sql.Text)
		}
	})

	blockedBy := client.Lock{
		BlockingPID: other.PID, BlockingStart: other.BackendStart,
		BlockedPID: shown.PID, BlockedStart: shown.BackendStart,
	}
	blocking := client.Lock{
		BlockingPID: shown.PID, BlockingStart: shown.BackendStart,
		BlockedPID: other.PID, BlockedStart: other.BackendStart,
	}

	DescribeTable("open the session that is the same backend",
		func(l client.Lock) {
			selectLockRow(lockRows([]client.Lock{l}, []client.Query{shown, other}))
			Expect(opened).To(Equal([]string{other.QueryText}))
		},
		Entry("blocker", blockedBy),
		Entry("blocked", blocking),
	)

	DescribeTable("open nothing when the PID now belongs to another backend",
		func(l client.Lock) {
			selectLockRow(lockRows([]client.Lock{l}, []client.Query{shown, reused}))
			Expect(opened).To(BeEmpty())
		},
		Entry("blocker", blockedBy),
		Entry("blocked", blocking),
	)
})
