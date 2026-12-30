package view

import (
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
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
	query := func(pid int, user, state string, start time.Time) client.Query {
		q := sampleQuery()
		q.PID, q.User, q.State, q.QueryStart = pid, user, state, start
		q.BackendStart = backendStart.Add(time.Duration(pid) * time.Second)
		return q
	}

	Describe("queries", func() {
		var v *Queries
		BeforeEach(func() {
			v = NewQueriesView(nil, nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})

		It("cancels the statement of the selected row, pinned to its query_start", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart.Add(time.Second))})
			v.render()
			v.table.Select(2, 0)

			press(v.table, 'c')
			Expect(host.opened).To(Equal(1))
			host.press(char('y'))
			host.drain()
			Expect(sig.cancels).To(HaveLen(1))
			Expect(sig.cancels[0].Backend.PID).To(Equal(11))
			Expect(sig.cancels[0].Scope).To(Equal(client.ScopeQuery))
			Expect(sig.cancels[0].Start).To(Equal(queryStart.Add(time.Second)))
		})

		It("keeps the cursor on the same session when the table re-sorts", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)})
			v.render()
			v.table.Select(1, 0) // alice
			// A refresh swaps the rows; the selection follows alice to row 2.
			v.model.SetRows([]client.Query{query(11, "bob", "active", queryStart), query(10, "alice", "active", queryStart)})
			v.render()
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(2))

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend.PID).To(Equal(10))
			Expect(sig.kills[0].Scope).To(Equal(client.ScopeQuery))
		})

		It("does not carry the selection to a new statement of the same session", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)})
			v.render()
			v.table.Select(2, 0)
			// bob moved on to another statement: a different identity, so the
			// cursor is clamped by position and nothing is pinned to the old one.
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart.Add(time.Minute))})
			v.render()
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(2))
			press(v.table, 'c')
			host.press(char('y'))
			host.drain()
			Expect(sig.cancels[0].Start).To(Equal(queryStart.Add(time.Minute)))
		})

		It("clamps the cursor when the selected session is gone", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)})
			v.render()
			v.table.Select(2, 0)
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart)})
			v.render()
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(1))
		})

		It("keeps rows and data aligned while a filter hides rows", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)})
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

		It("refuses a second request while one is in flight, with and without the dialog", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart), query(11, "bob", "active", queryStart)})
			v.render()
			v.table.Select(1, 0)
			press(v.table, 'c')
			host.press(char('y')) // sent, outcome not yet posted
			press(v.table, 'c')
			Expect(host.opened).To(Equal(1)) // no second dialog
			Expect(host.flashes).NotTo(BeEmpty())
			host.drain()
			Expect(sig.cancels).To(HaveLen(1))

			quiet := NewKiller(sig, &fakeGuards{}, host, false)
			now := time.Now()
			quiet.now = func() time.Time { return now }
			v.SetKiller(quiet)
			press(v.table, 'c')
			host.drain()
			Expect(sig.cancels).To(HaveLen(2))
			v.table.Select(2, 0)
			press(v.table, 'c') // held key: the list has not refreshed
			Expect(sig.cancels).To(HaveLen(2))
			now = now.Add(2 * settleAfter)
			press(v.table, 'c')
			host.drain()
			Expect(sig.cancels).To(HaveLen(3))
		})

		It("refuses a completed row without a dialog", func() {
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart)})
			v.render()
			v.model.SetRows(nil)
			v.model.SetHistory([]client.Query{query(10, "alice", "completed", queryStart)})
			v.render()
			v.table.Select(1, 0)

			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
			Expect(notified).To(ConsistOf(ContainSubstring("already finished")))
			Expect(sig.sent()).To(BeZero())
		})

		It("is refused in a read-only profile, without a dialog", func() {
			sig.readOnly = true
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart)})
			v.render()
			v.table.Select(1, 0)
			press(v.table, 't')
			Expect(host.opened).To(BeZero())
			Expect(host.flashes).To(ConsistOf(ReadOnlyMessage))
			Expect(sig.sent()).To(BeZero())
		})

		It("does nothing without a killer", func() {
			v.SetKiller(nil)
			v.model.SetRows([]client.Query{query(10, "alice", "active", queryStart)})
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
			v = NewTransactionsView(nil, nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})
		txn := func(pid int, xs time.Time) client.Transaction {
			t := sampleTxn()
			t.PID, t.XactStart = pid, xs
			return t
		}

		It("terminates the selected transaction, pinned to its xact_start", func() {
			v.model.SetRows([]client.Transaction{txn(20, xactStart), txn(21, xactStart.Add(time.Second))})
			v.sortCol = "PID"
			v.sortAsc = true
			v.render()
			v.table.Select(2, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend.PID).To(Equal(21))
			Expect(sig.kills[0].Scope).To(Equal(client.ScopeTransaction))
			Expect(sig.kills[0].Start).To(Equal(xactStart.Add(time.Second)))
		})

		It("has no cancel key", func() {
			v.model.SetRows([]client.Transaction{txn(20, xactStart)})
			v.render()
			v.table.Select(1, 0)
			press(v.table, 'c')
			Expect(host.opened).To(BeZero())
			Expect(sig.sent()).To(BeZero())
		})

		It("refuses a completed row", func() {
			v.model.SetHistory([]client.Transaction{func() client.Transaction { t := txn(20, xactStart); t.State = "completed"; return t }()})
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
			v = NewLocksView(nil, nil)
			v.SetNotify(notify)
			v.SetKiller(killer)
		})
		lock := func(blocked, blocking int, app string) client.Lock {
			return client.Lock{
				BlockedPID: blocked, BlockingPID: blocking,
				BlockedStart: backendStart, BlockingStart: backendStart.Add(time.Duration(blocking) * time.Second),
				BlockingXactStart: xactStart.Add(time.Duration(blocking) * time.Second),
				BlockingApp:       app, BlockingBackendType: "client backend", LockType: "relation", Mode: "ShareLock",
			}
		}

		It("terminates the blocker of the selected row, pinned to its transaction", func() {
			v.model.SetRows([]client.Lock{lock(1, 30, "a"), lock(2, 31, "b")})
			v.render()
			v.table.Select(2, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Backend).To(Equal(client.BackendID{PID: 31, BackendStart: backendStart.Add(31 * time.Second)}))
			Expect(sig.kills[0].Scope).To(Equal(client.ScopeTransaction))
			Expect(sig.kills[0].Start).To(Equal(xactStart.Add(31 * time.Second)))
		})

		It("keeps the cursor on the same lock when rows re-sort", func() {
			v.model.SetRows([]client.Lock{lock(1, 30, "a"), lock(2, 31, "b")})
			v.render()
			v.table.Select(1, 0)
			v.model.SetRows([]client.Lock{lock(2, 31, "b"), lock(1, 30, "a")})
			v.render()
			row, _ := v.table.GetSelection()
			Expect(row).To(Equal(2))
		})

		It("follows the filter: the row on screen is the one signaled", func() {
			v.model.SetRows([]client.Lock{lock(1, 30, "a"), lock(2, 31, "b")})
			v.filterText = "b"
			v.render()
			v.table.Select(1, 0)

			press(v.table, 't')
			host.press(char('y'))
			host.drain()
			Expect(sig.kills[0].Backend.PID).To(Equal(31))
		})

		It("leaves other keys alone", func() {
			v.model.SetRows([]client.Lock{lock(1, 30, "a")})
			v.render()
			v.table.Select(1, 0)
			ev := tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone)
			v.table.InputHandler()(ev, func(tview.Primitive) {})
			Expect(host.opened).To(BeZero())
		})
	})
})
