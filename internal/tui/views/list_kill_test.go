package views

import (
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
)

// The list views build the kill request from the row selected when the key is
// pressed, out of the data the table is drawing; they never read a PID back out
// of a cell or look the session up again.
var _ = Describe("kill keys in the list views", func() {
	var (
		sig      *fakeSignaler
		host     *fakeHost
		killer   *Killer
		notified []string
	)
	BeforeEach(func() {
		sig, host = &fakeSignaler{}, newFakeHost()
		killer = NewKiller(sig, &fakeGuards{}, host, true)
		notified = nil
	})
	notify := func(m string) { notified = append(notified, m) }

	press := func(t *tview.Table, r rune) {
		t.InputHandler()(char(r), func(tview.Primitive) {})
	}
	query := func(pid int, user, state string, start time.Time) db.Query {
		q := sampleQuery()
		q.PID, q.User, q.State, q.QueryStart = pid, user, state, start
		q.BackendStart = backendStart.Add(time.Duration(pid) * time.Second)
		return q
	}

	Describe("queries", func() {
		var v *Queries
		BeforeEach(func() {
			v = NewQueriesView(nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})

		It("cancels the statement of the selected row, pinned to its query_start", func() {
			v.queries = []db.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart.Add(time.Second))}
			v.render()
			v.table.Select(2, 0)

			press(v.table, 'c')
			Expect(host.opened).To(Equal(1))
			host.press(char('y'))
			host.drain()
			Expect(sig.cancels).To(HaveLen(1))
			Expect(sig.cancels[0].Backend.PID).To(Equal(11))
			Expect(sig.cancels[0].Scope).To(Equal(db.ScopeQuery))
			Expect(sig.cancels[0].Start).To(Equal(queryStart.Add(time.Second)))
		})

		It("uses what is drawn when the table re-sorts under the cursor", func() {
			v.queries = []db.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)}
			v.render()
			v.table.Select(1, 0)
			// A refresh swaps the rows before the key arrives; the cursor stays on row 1.
			v.queries = []db.Query{query(11, "bob", "active", queryStart), query(10, "alice", "active", queryStart)}
			v.render()

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend.PID).To(Equal(11))
			Expect(sig.kills[0].Scope).To(Equal(db.ScopeBackend))
		})

		It("keeps rows and data aligned while a filter hides rows", func() {
			v.queries = []db.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)}
			v.filterText = "bob"
			v.render()
			Expect(v.table.GetRowCount()).To(Equal(2)) // header and bob
			v.table.Select(1, 0)

			press(v.table, 'c')
			host.press(char('y'))
			host.drain()
			Expect(sig.cancels).To(HaveLen(1))
			Expect(sig.cancels[0].Backend.PID).To(Equal(11))
		})

		It("refuses a completed row without a dialog", func() {
			v.queries = []db.Query{query(10, "alice", "active", queryStart)}
			v.render()
			v.queries = nil
			v.completed = []db.Query{query(10, "alice", "completed", queryStart)}
			v.render()
			v.table.Select(1, 0)

			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
			Expect(notified).To(ConsistOf(ContainSubstring("already finished")))
			Expect(sig.sent()).To(BeZero())
		})

		It("is refused in a read-only profile, without a dialog", func() {
			sig.readOnly = true
			v.queries = []db.Query{query(10, "alice", "active", queryStart)}
			v.render()
			v.table.Select(1, 0)
			press(v.table, 't')
			Expect(host.opened).To(BeZero())
			Expect(host.flashes).To(ConsistOf(ReadOnlyMessage))
			Expect(sig.sent()).To(BeZero())
		})

		It("does nothing without a killer", func() {
			v.SetKiller(nil)
			v.queries = []db.Query{query(10, "alice", "active", queryStart)}
			v.render()
			v.table.Select(1, 0)
			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
		})

		It("does nothing on an empty table", func() {
			v.render()
			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
		})
	})

	Describe("transactions", func() {
		var v *Transactions
		BeforeEach(func() {
			v = NewTransactionsView(nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})
		txn := func(pid int, xs time.Time) db.Transaction {
			t := sampleTxn()
			t.PID, t.XactStart = pid, xs
			return t
		}

		It("terminates the selected transaction, pinned to its xact_start", func() {
			v.data = []db.Transaction{txn(20, xactStart), txn(21, xactStart.Add(time.Second))}
			v.sortCol = "PID"
			v.sortAsc = true
			v.render()
			v.table.Select(2, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend.PID).To(Equal(21))
			Expect(sig.kills[0].Scope).To(Equal(db.ScopeTransaction))
			Expect(sig.kills[0].Start).To(Equal(xactStart.Add(time.Second)))
		})

		It("has no cancel key", func() {
			v.data = []db.Transaction{txn(20, xactStart)}
			v.render()
			v.table.Select(1, 0)
			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
			Expect(sig.sent()).To(BeZero())
		})

		It("refuses a completed row", func() {
			v.completed = []db.Transaction{func() db.Transaction { t := txn(20, xactStart); t.State = "completed"; return t }()}
			v.render()
			v.table.Select(1, 0)
			press(v.table, 't')
			Expect(host.opened).To(BeZero())
			Expect(notified).To(ConsistOf(ContainSubstring("already finished")))
		})
	})

	Describe("locks", func() {
		var v *Locks
		BeforeEach(func() {
			v = NewLocksView(nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})
		lock := func(blocked, blocking int, app string) db.Lock {
			return db.Lock{
				BlockedPID: blocked, BlockingPID: blocking,
				BlockedStart: backendStart, BlockingStart: backendStart.Add(time.Duration(blocking) * time.Second),
				BlockingApp: app, BlockingBackendType: "client backend", LockType: "relation", Mode: "ShareLock",
			}
		}

		It("terminates the blocker of the selected row, pinned to its backend", func() {
			v.data = []db.Lock{lock(1, 30, "a"), lock(2, 31, "b")}
			v.render()
			v.table.Select(2, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend).To(Equal(db.BackendID{PID: 31, BackendStart: backendStart.Add(31 * time.Second)}))
			Expect(sig.kills[0].Scope).To(Equal(db.ScopeBackend))
		})

		It("follows the filter: the row on screen is the one signaled", func() {
			v.data = []db.Lock{lock(1, 30, "a"), lock(2, 31, "b")}
			v.filterText = "b"
			v.render()
			v.table.Select(1, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills[0].Backend.PID).To(Equal(31))
		})

		It("leaves other keys alone", func() {
			v.data = []db.Lock{lock(1, 30, "a")}
			v.render()
			v.table.Select(1, 0)
			ev := tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone)
			v.table.InputHandler()(ev, func(tview.Primitive) {})
			Expect(host.opened).To(BeZero())
		})
	})
})
