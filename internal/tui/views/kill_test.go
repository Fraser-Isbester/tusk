package views

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var (
	backendStart = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	queryStart   = backendStart.Add(time.Minute)
	xactStart    = backendStart.Add(30 * time.Second)
)

func sampleQuery() db.Query {
	return db.Query{
		ResourceBase: db.ResourceBase{
			PID: 4242, User: "alice", App: "billing", Database: "shop", ClientAddr: "10.0.0.7",
			State: "active", BackendType: "client backend", BackendStart: backendStart,
		},
		Duration: 90 * time.Second, QueryStart: queryStart,
		QueryText: "SELECT *\n  FROM orders\n WHERE id = 7",
	}
}

func sampleTxn() db.Transaction {
	return db.Transaction{
		ResourceBase: db.ResourceBase{
			PID: 777, User: "bob", App: "etl", Database: "shop", State: "idle in transaction",
			BackendType: "client backend", BackendStart: backendStart,
		},
		XactStart: xactStart, XactDuration: 5 * time.Minute, QueryText: "UPDATE t SET a = 1",
	}
}

func key(k tcell.Key) *tcell.EventKey  { return tcell.NewEventKey(k, 0, tcell.ModNone) }
func char(r rune) *tcell.EventKey      { return tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone) }
func target(req KillRequest) db.Target { return req.Target }
func mustReq(r KillRequest, err error) KillRequest {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return r
}

var _ = Describe("kill requests", func() {
	Describe("target construction", func() {
		It("cancels a query row by its statement: backend and query_start", func() {
			q := sampleQuery()
			req := mustReq(CancelQueryRequest(q))
			Expect(req.Action).To(Equal(KillCancel))
			Expect(target(req)).To(Equal(db.QueryTarget(db.BackendID{PID: 4242, BackendStart: backendStart}, queryStart)))
			Expect(req.Target.Scope).To(Equal(db.ScopeQuery))
		})

		It("terminates a query row only while it still runs the statement shown", func() {
			req := mustReq(TerminateQueryRequest(sampleQuery()))
			Expect(req.Action).To(Equal(KillTerminate))
			Expect(target(req)).To(Equal(db.QueryTarget(db.BackendID{PID: 4242, BackendStart: backendStart}, queryStart)))
		})

		It("terminates a transaction row by its transaction", func() {
			req := mustReq(TerminateTransactionRequest(sampleTxn()))
			Expect(req.Action).To(Equal(KillTerminate))
			Expect(req.Target.Scope).To(Equal(db.ScopeTransaction))
			Expect(req.Target.Backend).To(Equal(db.BackendID{PID: 777, BackendStart: backendStart}))
			Expect(req.Target.Start).To(Equal(xactStart))
		})

		It("terminates the blocker of a lock row, not the blocked session", func() {
			blockerStart := backendStart.Add(time.Hour)
			l := db.Lock{
				BlockedPID: 11, BlockingPID: 22, BlockedStart: backendStart, BlockingStart: blockerStart,
				BlockingXactStart: xactStart,
				BlockingUser:      "carol", BlockingApp: "migrate", BlockingBackendType: "client backend",
				LockType: "relation", Mode: "AccessExclusiveLock", BlockingQuery: "ALTER TABLE t ...",
			}
			req := mustReq(TerminateBlockerRequest(l))
			Expect(req.Action).To(Equal(KillTerminate))
			Expect(target(req)).To(Equal(db.TransactionTarget(db.BackendID{PID: 22, BackendStart: blockerStart}, xactStart)))
			Expect(req.Subject.PID).To(Equal(22))
			Expect(req.Subject.User).To(Equal("carol"))
			Expect(req.Subject.Note).To(ContainSubstring("PID 11"))
		})

		It("is a snapshot: changing the row afterwards does not change the request", func() {
			q := sampleQuery()
			req := mustReq(CancelQueryRequest(q))
			q.PID = 1
			q.QueryStart = time.Now()
			Expect(req.Target.Backend.PID).To(Equal(4242))
			Expect(req.Target.Start).To(Equal(queryStart))
			Expect(req.Subject.PID).To(Equal(4242))
		})

		It("refuses rows that are not live", func() {
			for _, state := range []string{"completed", "ended"} {
				q := sampleQuery()
				q.State = state
				_, err := CancelQueryRequest(q)
				Expect(err).To(HaveOccurred())
				_, err = TerminateQueryRequest(q)
				Expect(err).To(HaveOccurred())
				t := sampleTxn()
				t.State = state
				_, err = TerminateTransactionRequest(t)
				Expect(err).To(HaveOccurred())
			}
		})

		It("refuses rows whose identity the monitoring role cannot see", func() {
			hidden := sampleQuery()
			hidden.BackendStart, hidden.State = time.Time{}, ""
			_, err := CancelQueryRequest(hidden)
			Expect(err).To(MatchError(ContainSubstring("pg_read_all_stats")))
			_, err = TerminateQueryRequest(hidden)
			Expect(err).To(MatchError(ContainSubstring("pg_read_all_stats")))

			noStart := sampleQuery()
			noStart.QueryStart = time.Unix(0, 0)
			_, err = CancelQueryRequest(noStart)
			Expect(err).To(HaveOccurred())
			// Terminate is pinned to the statement too, so it needs the start.
			_, err = TerminateQueryRequest(noStart)
			Expect(err).To(HaveOccurred())

			t := sampleTxn()
			t.XactStart = time.Time{}
			_, err = TerminateTransactionRequest(t)
			Expect(err).To(HaveOccurred())

			_, err = TerminateBlockerRequest(db.Lock{BlockingPID: 5})
			Expect(err).To(HaveOccurred())

			// A blocker whose transaction start is hidden is refused, not
			// narrowed to its backend.
			_, err = TerminateBlockerRequest(db.Lock{BlockingPID: 5, BlockingStart: backendStart})
			Expect(err).To(MatchError(ContainSubstring("pg_read_all_stats")))
		})

		It("says an entry with no identity of its own is not hidden by privileges", func() {
			history := sampleQuery() // a transaction-history entry has no backend_start
			history.BackendStart = time.Time{}
			_, err := CancelQueryRequest(history)
			Expect(err).To(MatchError(ContainSubstring("no verified identity")))
			Expect(err).NotTo(MatchError(ContainSubstring("pg_read_all_stats")))

			fresh := sampleQuery() // a session that has run nothing has no query_start
			fresh.QueryStart = time.Time{}
			_, err = TerminateQueryRequest(fresh)
			Expect(err).To(MatchError(ContainSubstring("no verified identity")))
			Expect(err).NotTo(MatchError(ContainSubstring("pg_read_all_stats")))

			t := sampleTxn()
			t.XactStart = time.Time{}
			_, err = TerminateTransactionRequest(t)
			Expect(err).To(MatchError(ContainSubstring("no verified identity")))
		})
	})

	Describe("violation requests", func() {
		It("carries the violation's own target and action, with its snapshot", func() {
			q := sampleQuery()
			v := rules.Violation{
				RuleName: "slow", ActionName: "cancel", ActionGated: true, QuerySnap: &q,
				Target: db.QueryTarget(q.ID(), q.QueryStart),
			}
			req, ok := ViolationRequest(v)
			Expect(ok).To(BeTrue())
			Expect(req.Action).To(Equal(KillCancel))
			Expect(req.Target).To(Equal(v.Target))
			Expect(req.Subject.App).To(Equal("billing"))
			Expect(req.Subject.Note).To(ContainSubstring("slow"))
		})

		It("is confirmed for a gated action the TUI does not know, by its name", func() {
			q := sampleQuery()
			v := rules.Violation{
				RuleName: "hook", ActionName: "webhook", ActionGated: true, QuerySnap: &q,
				Target: db.QueryTarget(q.ID(), q.QueryStart),
			}
			req, ok := ViolationRequest(v)
			Expect(ok).To(BeTrue())
			Expect(req.Action).To(Equal(KillAction("webhook")))
			Expect(req.Target).To(Equal(v.Target))
			text := NewConfirm(req).Text()
			Expect(text).To(ContainSubstring("webhook"))
			Expect(text).NotTo(ContainSubstring("Cancel the running query"))
		})

		It("is not a kill for a log action", func() {
			_, ok := ViolationRequest(rules.Violation{ActionName: "log"})
			Expect(ok).To(BeFalse())
		})

		It("describes the blocked session for a lock violation, like the engine's target", func() {
			l := db.Lock{BlockedPID: 11, BlockedUser: "dave", BlockedApp: "web", BlockedBackendType: "client backend"}
			v := rules.Violation{
				RuleName: "lockwait", ActionName: "terminate", ActionGated: true, LockSnap: &l,
				Target: db.BackendTarget(db.BackendID{PID: 11, BackendStart: backendStart}),
			}
			req, ok := ViolationRequest(v)
			Expect(ok).To(BeTrue())
			Expect(req.Subject.PID).To(Equal(11))
			Expect(req.Subject.User).To(Equal("dave"))
		})
	})
})

var _ = Describe("Confirm", func() {
	open := func() *Confirm { return NewConfirm(mustReq(TerminateQueryRequest(sampleQuery()))) }

	It("opens with No focused", func() {
		Expect(open().Focus()).To(Equal(ButtonNo))
	})

	It("does nothing destructive on Enter alone", func() {
		Expect(open().Handle(key(tcell.KeyEnter))).To(Equal(ConfirmNo))
	})

	It("confirms on y and Y whichever button is focused", func() {
		Expect(open().Handle(char('y'))).To(Equal(ConfirmYes))
		Expect(open().Handle(char('Y'))).To(Equal(ConfirmYes))
		c := open()
		Expect(c.Handle(key(tcell.KeyTab))).To(Equal(ConfirmPending))
		Expect(c.Handle(char('y'))).To(Equal(ConfirmYes))
	})

	It("dismisses on n, N and Esc whichever button is focused", func() {
		Expect(open().Handle(char('n'))).To(Equal(ConfirmNo))
		Expect(open().Handle(char('N'))).To(Equal(ConfirmNo))
		Expect(open().Handle(key(tcell.KeyEscape))).To(Equal(ConfirmNo))
		c := open()
		c.Handle(key(tcell.KeyTab))
		Expect(c.Handle(key(tcell.KeyEscape))).To(Equal(ConfirmNo))
	})

	It("needs Tab (or an arrow) and then Enter to confirm with the keyboard", func() {
		for _, move := range []tcell.Key{tcell.KeyTab, tcell.KeyBacktab, tcell.KeyLeft, tcell.KeyRight} {
			c := open()
			Expect(c.Handle(key(move))).To(Equal(ConfirmPending))
			Expect(c.Focus()).To(Equal(ButtonYes))
			Expect(c.Handle(key(tcell.KeyEnter))).To(Equal(ConfirmYes))
		}
		c := open()
		c.Handle(key(tcell.KeyTab))
		c.Handle(key(tcell.KeyTab))
		Expect(c.Focus()).To(Equal(ButtonNo))
		Expect(c.Handle(key(tcell.KeyEnter))).To(Equal(ConfirmNo))
	})

	It("ignores every other key, including the ones views use for kills", func() {
		c := open()
		for _, r := range "ctqhjk/: 1" {
			Expect(c.Handle(char(r))).To(Equal(ConfirmPending), string(r))
		}
		Expect(c.Handle(key(tcell.KeyDown))).To(Equal(ConfirmPending))
		Expect(c.Focus()).To(Equal(ButtonNo))
	})

	It("decides once: later keys, such as a held y, do nothing", func() {
		c := open()
		Expect(c.Handle(char('y'))).To(Equal(ConfirmYes))
		Expect(c.Handle(char('y'))).To(Equal(ConfirmPending))
		Expect(c.Handle(key(tcell.KeyEnter))).To(Equal(ConfirmPending))
	})

	It("keeps the request it was opened with", func() {
		req := mustReq(CancelQueryRequest(sampleQuery()))
		c := NewConfirm(req)
		c.Handle(char('y'))
		Expect(c.Request()).To(Equal(req))
	})

	Describe("Text", func() {
		It("shows what will be signaled", func() {
			text := NewConfirm(mustReq(CancelQueryRequest(sampleQuery()))).Text()
			for _, want := range []string{"Cancel", "4242", "alice", "billing", "shop", "10.0.0.7", "active", "1m30s", "SELECT * FROM orders WHERE id = 7"} {
				Expect(text).To(ContainSubstring(want))
			}
			Expect(text).NotTo(ContainSubstring("rolls back"))
		})

		It("says a terminate ends the session and rolls back its transaction", func() {
			text := NewConfirm(mustReq(TerminateTransactionRequest(sampleTxn()))).Text()
			Expect(text).To(ContainSubstring("Terminate session PID 777"))
			Expect(text).To(ContainSubstring("ends the session and rolls back its open transaction"))
			Expect(text).To(ContainSubstring("5m0s"))
			Expect(text).To(ContainSubstring("-")) // no client address in the row
		})

		It("shows the query on one truncated line", func() {
			q := sampleQuery()
			q.QueryText = "SELECT '" + strings.Repeat("x", 500) + "'\nFROM t"
			text := NewConfirm(mustReq(CancelQueryRequest(q))).Text()
			var line string
			for _, l := range strings.Split(text, "\n") {
				if strings.Contains(l, "Query") && strings.Contains(l, "SELECT") {
					line = l
				}
			}
			Expect(line).NotTo(BeEmpty())
			Expect(line).To(HaveSuffix("...[-]"))
			Expect(len(line)).To(BeNumerically("<", 120))
		})

		It("strips bidi and zero-width format characters from every field", func() {
			q := sampleQuery()
			q.App = "pay\u202emen\u200bts"
			q.User = "ali\u2066ce"
			q.QueryText = "SELECT \u202e'x'\ufeff"
			text := NewConfirm(mustReq(CancelQueryRequest(q))).Text()
			for _, r := range []string{"\u202e", "\u200b", "\u2066", "\ufeff"} {
				Expect(text).NotTo(ContainSubstring(r))
			}
			Expect(text).To(ContainSubstring("paymen" + "ts"))
			Expect(text).To(ContainSubstring("alice"))
			o := KillOutcome{Kind: KillRefused, Message: "blocked \u202eby guard"}
			Expect(o.Markup()).NotTo(ContainSubstring("\u202e"))
		})

		It("escapes tags and strips control characters from server-supplied text", func() {
			q := sampleQuery()
			q.App = "evil[red]\x1b[2Japp"
			q.QueryText = "SELECT '[green]'\r\n\x07"
			text := NewConfirm(mustReq(CancelQueryRequest(q))).Text()
			Expect(text).NotTo(ContainSubstring("\x1b"))
			Expect(text).NotTo(ContainSubstring("\x07"))
			Expect(text).NotTo(ContainSubstring("\r"))
			Expect(text).To(ContainSubstring("evil[red[]"))
			Expect(text).To(ContainSubstring("'[green[]'"))
		})

		It("marks the focused button", func() {
			c := NewConfirm(mustReq(CancelQueryRequest(sampleQuery())))
			before := c.Text()
			c.Handle(key(tcell.KeyTab))
			Expect(c.Text()).NotTo(Equal(before))
		})
	})
})

var _ = Describe("Classify", func() {
	req := mustReq(CancelQueryRequest(sampleQuery()))
	terminate := mustReq(TerminateQueryRequest(sampleQuery()))

	It("reports success per action", func() {
		o := Classify(req, nil)
		Expect(o.Kind).To(Equal(KillSent))
		Expect(o.OK()).To(BeTrue())
		Expect(o.Message).To(ContainSubstring("4242"))
		Expect(Classify(terminate, nil).Message).To(ContainSubstring("Terminated"))
	})

	DescribeTable("classifies failures by error identity, not text",
		func(err error, want KillOutcomeKind) {
			o := Classify(req, err)
			Expect(o.Kind).To(Equal(want))
			Expect(o.OK()).To(BeFalse())
			Expect(o.Message).NotTo(BeEmpty())
		},
		Entry("read-only", fmt.Errorf("x: %w", db.ErrReadOnly), KillReadOnly),
		Entry("gone", fmt.Errorf("pid 4242: %w", db.ErrBackendGone), KillGone),
		Entry("identity unknown", fmt.Errorf("pid 4242: %w", db.ErrIdentityUnknown), KillIdentityUnknown),
		Entry("guarded", &db.GuardedError{PID: 4242, Reason: "superuser"}, KillGuarded),
		Entry("insufficient privilege, whatever the message says",
			fmt.Errorf("pg_cancel_backend: %w", &pgconn.PgError{Code: "42501", Message: "irgendwas anderes"}), KillNoPrivilege),
		Entry("another SQLSTATE that mentions privilege in its text",
			&pgconn.PgError{Code: "57014", Message: "permission denied insufficient privilege"}, KillFailed),
		Entry("anything else", errors.New("boom"), KillFailed),
	)

	It("tells the user a vanished session or query has ended", func() {
		Expect(Classify(req, db.ErrBackendGone).Message).To(ContainSubstring("session or query has ended"))
	})

	It("names the guard that refused", func() {
		o := Classify(req, &db.GuardedError{PID: 4242, Reason: "superuser"})
		Expect(o.Message).To(ContainSubstring("protect.superusers"))
	})

	It("keeps the error for logging and escapes its text for display", func() {
		o := Classify(terminate, errors.New("bad [red]"))
		Expect(o.Err).To(MatchError("bad [red]"))
		Expect(o.Markup()).To(ContainSubstring("[red[]"))
	})
})
