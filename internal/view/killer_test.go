package view

import (
	"context"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

type fakeSignaler struct {
	mu       sync.Mutex
	readOnly bool
	err      error
	cancels  []client.Target
	kills    []client.Target
}

func (f *fakeSignaler) ReadOnly() bool { return f.readOnly }
func (f *fakeSignaler) CancelQueryByID(_ context.Context, t client.Target) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, t)
	return f.err
}
func (f *fakeSignaler) TerminateBackendByID(_ context.Context, t client.Target) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills = append(f.kills, t)
	return f.err
}
func (f *fakeSignaler) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cancels) + len(f.kills)
}

type fakeGuards struct {
	refuse  *rules.Refusal
	checked []rules.Subject
}

func (g *fakeGuards) Check(s rules.Subject) *rules.Refusal {
	g.checked = append(g.checked, s)
	return g.refuse
}
func (g *fakeGuards) SignalGuard() client.Guard {
	return client.Guard{ClientBackendOnly: true, NotSuperuser: true, NotReplication: true}
}

// fakeHost records what the Killer asks of the application. Post collects its
// functions so a spec runs them on its own goroutine, like the UI goroutine.
type fakeHost struct {
	modal   tview.Primitive
	opened  int
	closed  int
	flashes []string
	posts   chan func()
}

func newFakeHost() *fakeHost { return &fakeHost{posts: make(chan func(), 16)} }

func (h *fakeHost) ShowModal(p tview.Primitive) { h.modal = p; h.opened++ }
func (h *fakeHost) CloseModal()                 { h.modal = nil; h.closed++ }
func (h *fakeHost) Flash(msg string)            { h.flashes = append(h.flashes, msg) }
func (h *fakeHost) Post(f func())               { h.posts <- f }

// press delivers a key to the open dialog through tview's own input path, with
// focus set the way the application sets it.
func (h *fakeHost) press(ev *tcell.EventKey) {
	GinkgoHelper()
	Expect(h.modal).NotTo(BeNil(), "no dialog is open")
	var focus func(tview.Primitive)
	focus = func(p tview.Primitive) { p.Focus(focus) }
	focus(h.modal)
	h.modal.InputHandler()(ev, focus)
}

// drain runs the next function posted to the UI goroutine.
func (h *fakeHost) drain() {
	GinkgoHelper()
	select {
	case f := <-h.posts:
		f()
	case <-time.After(5 * time.Second):
		Fail("nothing was posted to the UI goroutine")
	}
}

var _ = Describe("Killer", func() {
	var (
		sig    *fakeSignaler
		guards *fakeGuards
		host   *fakeHost
		killer *Killer
		got    []KillOutcome
		done   func(KillOutcome)
	)
	BeforeEach(func() {
		sig, guards, host = &fakeSignaler{}, &fakeGuards{}, newFakeHost()
		killer = NewKiller(sig, guards, host, true)
		got = nil
		done = func(o KillOutcome) { got = append(got, o) }
	})

	cancelReq := func() KillRequest { return mustReq(CancelQueryRequest(sampleQuery())) }
	termReq := func() KillRequest { return mustReq(TerminateQueryRequest(sampleQuery())) }

	Describe("guards at confirm time", func() {
		It("checks again when yes is pressed and refuses what became protected meanwhile", func() {
			killer.Request(termReq(), done)
			Expect(killer.Confirming()).To(BeTrue())
			guards.refuse = &rules.Refusal{Guard: "protect.apps", Detail: "pg_dump"} // roles or config refreshed
			host.press(char('y'))
			Expect(sig.sent()).To(BeZero())
			Expect(killer.Confirming()).To(BeFalse())
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillRefused))
			Expect(got[0].Message).To(ContainSubstring("protect.apps"))
		})
	})

	Describe("one request at a time", func() {
		It("refuses a second request while the first is in flight, with a status message", func() {
			killer.Request(cancelReq(), done)
			host.press(char('y'))
			killer.Request(cancelReq(), done)
			Expect(host.opened).To(Equal(1))
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillRefused))
			Expect(host.flashes).NotTo(BeEmpty())
			host.drain()
			Expect(sig.sent()).To(Equal(1))
		})

		It("holds a request made without a dialog until the list has had time to refresh", func() {
			quiet := NewKiller(sig, guards, host, false)
			now := time.Now()
			quiet.now = func() time.Time { return now }
			quiet.Request(cancelReq(), done)
			host.drain()
			quiet.Request(cancelReq(), done)
			Expect(sig.sent()).To(Equal(1))
			Expect(got[len(got)-1].Kind).To(Equal(KillRefused))
			now = now.Add(2 * settleAfter)
			quiet.Request(cancelReq(), done)
			host.drain()
			Expect(sig.sent()).To(Equal(2))
		})
	})

	Describe("with confirmation", func() {
		It("opens a dialog and sends nothing until it is answered", func() {
			killer.Request(cancelReq(), done)
			Expect(host.opened).To(Equal(1))
			Expect(killer.Confirming()).To(BeTrue())
			Expect(sig.sent()).To(BeZero())
			Expect(got).To(BeEmpty())
		})

		It("sends nothing when Enter is pressed on the default button", func() {
			killer.Request(termReq(), done)
			host.press(key(tcell.KeyEnter))
			Expect(host.closed).To(Equal(1))
			Expect(killer.Confirming()).To(BeFalse())
			Consistently(sig.sent).Should(BeZero())
			Expect(host.posts).To(BeEmpty())
			Expect(got).To(BeEmpty())
		})

		It("sends nothing on n or Esc", func() {
			for _, ev := range []*tcell.EventKey{char('n'), key(tcell.KeyEscape)} {
				killer.Request(termReq(), done)
				host.press(ev)
				Expect(killer.Confirming()).To(BeFalse())
			}
			Consistently(sig.sent).Should(BeZero())
		})

		It("keeps the dialog open and sends nothing for other keys", func() {
			killer.Request(termReq(), done)
			host.press(char('t'))
			host.press(char('c'))
			host.press(key(tcell.KeyTab))
			Expect(killer.Confirming()).To(BeTrue())
			Expect(host.closed).To(BeZero())
			Expect(sig.sent()).To(BeZero())
		})

		It("sends the cancel it was opened with, once, on y", func() {
			req := cancelReq()
			killer.Request(req, done)
			host.press(char('y'))
			host.drain()

			Expect(sig.cancels).To(HaveLen(1))
			Expect(sig.kills).To(BeEmpty())
			sent := sig.cancels[0]
			Expect(sent.Backend).To(Equal(req.Target.Backend))
			Expect(sent.Scope).To(Equal(client.ScopeQuery))
			Expect(sent.Start).To(Equal(req.Target.Start))
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillSent))
			Expect(host.flashes).To(ConsistOf(got[0].Message))
			Expect(killer.Confirming()).To(BeFalse())
		})

		It("terminates on Tab then Enter, and puts the signal-time guard on the target", func() {
			killer.Request(termReq(), done)
			host.press(key(tcell.KeyTab))
			host.press(key(tcell.KeyEnter))
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(sig.kills[0].Scope).To(Equal(client.ScopeQuery))
			g := guards.SignalGuard()
			app := "billing" // the application_name the guards were checked with
			g.ExpectApp = &app
			Expect(sig.kills[0].Guard).To(Equal(g))
		})

		It("reports a session that changed as ended, from the identity check", func() {
			sig.err = client.ErrBackendGone
			killer.Request(cancelReq(), done)
			host.press(char('y'))
			host.drain()
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillGone))
			Expect(host.flashes[0]).To(ContainSubstring("session or query has ended"))
		})

		It("ignores a second request while one is open", func() {
			killer.Request(cancelReq(), done)
			killer.Request(termReq(), done)
			Expect(host.opened).To(Equal(1))
		})
	})

	Describe("refusals", func() {
		It("refuses in a read-only profile without a dialog", func() {
			sig.readOnly = true
			killer.Request(termReq(), done)
			Expect(host.opened).To(BeZero())
			Expect(sig.sent()).To(BeZero())
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillReadOnly))
			Expect(host.flashes).To(ConsistOf(ReadOnlyMessage))
		})

		It("refuses a guarded session, naming the guard, without a dialog", func() {
			guards.refuse = &rules.Refusal{Guard: "protect.superusers", Detail: `role "postgres" is a superuser`}
			killer.Request(termReq(), done)
			Expect(host.opened).To(BeZero())
			Expect(sig.sent()).To(BeZero())
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillRefused))
			Expect(got[0].Message).To(And(ContainSubstring("protect.superusers"), ContainSubstring("4242")))
			Expect(guards.checked).To(ConsistOf(rules.Subject{PID: 4242, BackendType: "client backend", User: "alice", App: "billing"}))
		})

		It("refuses a target it cannot verify", func() {
			req := cancelReq()
			req.Target.Backend.BackendStart = time.Time{}
			killer.Request(req, done)
			Expect(host.opened).To(BeZero())
			Expect(got).To(HaveLen(1))
			Expect(got[0].Message).To(ContainSubstring("pg_read_all_stats"))
		})
	})

	Describe("without confirmation (confirm_kills: false)", func() {
		BeforeEach(func() { killer = NewKiller(sig, guards, host, false) })

		It("sends at once, off the calling goroutine, and still reports", func() {
			killer.Request(termReq(), done)
			Expect(host.opened).To(BeZero())
			host.drain()
			Expect(sig.kills).To(HaveLen(1))
			Expect(got).To(HaveLen(1))
			Expect(got[0].Kind).To(Equal(KillSent))
		})

		It("still applies the guards and read-only", func() {
			guards.refuse = &rules.Refusal{Guard: "protect.self", Detail: "own session"}
			killer.Request(termReq(), done)
			Expect(sig.sent()).To(BeZero())
			Expect(got[0].Message).To(ContainSubstring("protect.self"))

			guards.refuse = nil
			sig.readOnly = true
			killer.Request(termReq(), done)
			Expect(sig.sent()).To(BeZero())
			Expect(got[1].Kind).To(Equal(KillReadOnly))
		})
	})

	Describe("classifying the outcome of a confirmed kill", func() {
		It("reports a guard refusal from the database", func() {
			sig.err = &client.GuardedError{PID: 4242, Reason: "backend_type"}
			killer.Request(termReq(), done)
			host.press(char('y'))
			host.drain()
			Expect(got[0].Kind).To(Equal(KillGuarded))
		})
	})

	Describe("rule actions", func() {
		violationReq := func() KillRequest {
			q := sampleQuery()
			req, ok := ViolationRequest(rules.Violation{RuleName: "r", ActionName: "terminate", QuerySnap: &q,
				Target: client.BackendTarget(q.ID())})
			Expect(ok).To(BeTrue())
			return req
		}

		It("runs the action only after confirmation", func() {
			ran := make(chan struct{}, 1)
			var msgs []string
			killer.RequestAction(violationReq(), func() string { ran <- struct{}{}; return "executed terminate on PID 4242" },
				func(m string) { msgs = append(msgs, m) }, nil)
			Expect(ran).NotTo(Receive())
			host.press(key(tcell.KeyEnter))
			Consistently(ran).ShouldNot(Receive())

			killer.RequestAction(violationReq(), func() string { ran <- struct{}{}; return "executed terminate on PID 4242" },
				func(m string) { msgs = append(msgs, m) }, nil)
			host.press(char('y'))
			host.drain()
			Expect(ran).To(Receive())
			Expect(msgs).To(ConsistOf("executed terminate on PID 4242"))
		})

		It("refuses a guarded session before asking", func() {
			guards.refuse = &rules.Refusal{Guard: "protect.apps", Detail: "pg_dump"}
			var msgs []string
			killer.RequestAction(violationReq(), func() string { Fail("ran"); return "" }, func(m string) { msgs = append(msgs, m) }, nil)
			Expect(host.opened).To(BeZero())
			Expect(msgs).To(HaveLen(1))
			Expect(msgs[0]).To(ContainSubstring("protect.apps"))
		})

		It("tells refused about a refusal made here, so the violation can log it", func() {
			guards.refuse = &rules.Refusal{Guard: "protect.apps", Detail: "pg_dump"}
			var logged []string
			killer.RequestAction(violationReq(), func() string { Fail("ran"); return "" }, nil,
				func(m string) { logged = append(logged, m) })
			Expect(logged).To(HaveLen(1))
			Expect(logged[0]).To(ContainSubstring("protect.apps"))
		})

		It("does not tell refused about what the engine itself refuses", func() {
			sig.readOnly = true
			called := false
			killer.RequestAction(violationReq(), func() string { return "skipped" }, nil, func(string) { called = true })
			host.drain()
			Expect(called).To(BeFalse())
		})

		It("hands a read-only profile straight to the engine, which refuses and logs it", func() {
			sig.readOnly = true
			var msgs []string
			killer.RequestAction(violationReq(), func() string { return "action skipped: blocked by guard readonly" },
				func(m string) { msgs = append(msgs, m) }, nil)
			Expect(host.opened).To(BeZero())
			host.drain()
			Expect(msgs).To(ConsistOf("action skipped: blocked by guard readonly"))
		})
	})
})
