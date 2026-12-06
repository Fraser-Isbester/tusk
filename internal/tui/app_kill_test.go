package tui

import (
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// These specs run the real application on tview's simulation screen, with a
// pool that never connects (it is lazy), and drive it with injected key events.
var _ = Describe("kill dialog in the application", func() {
	const lazyDSN = "postgres://nobody@127.0.0.1:1/none?connect_timeout=1"

	var (
		app *App
		sim tcell.SimulationScreen
		end chan struct{}
	)
	// onUI runs f on the UI goroutine and waits for it.
	onUI := func(f func()) {
		GinkgoHelper()
		ran := make(chan struct{})
		app.app.QueueUpdate(func() { f(); close(ran) })
		Eventually(ran).WithTimeout(5 * time.Second).Should(BeClosed())
	}
	start := func(readonlyDB bool) {
		var opts []db.Option
		if readonlyDB {
			opts = append(opts, db.WithReadOnly())
		}
		d, err := db.New(lazyDSN, opts...)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		// No guards that need role data: the pool is not connected.
		safety := rules.Safety{}
		app = NewApp(testSessionWith(func(p *session.Parts) {
			p.ConnUser, p.Source, p.Safety = "nobody", d, &safety
		}), &config.Config{})
		sim = tcell.NewSimulationScreen("")
		Expect(sim.Init()).To(Succeed())
		sim.SetSize(120, 40)
		app.app.SetScreen(sim)
		app.app.SetRoot(app.layout, true)
		end = make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(end)
			_ = app.app.Run()
		}()
		onUI(func() {}) // the loop is running
		DeferCleanup(func() {
			app.app.Stop()
			Eventually(end).WithTimeout(5 * time.Second).Should(BeClosed())
		})
	}
	inject := func(r rune) {
		GinkgoHelper()
		Expect(sim.PostEvent(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))).To(Succeed())
	}
	injectKey := func(k tcell.Key) {
		GinkgoHelper()
		Expect(sim.PostEvent(tcell.NewEventKey(k, 0, tcell.ModNone))).To(Succeed())
	}
	request := func() *views.KillOutcome {
		GinkgoHelper()
		var out *views.KillOutcome
		onUI(func() {
			now := time.Now()
			req, err := views.CancelQueryRequest(db.Query{
				ResourceBase: db.ResourceBase{PID: 4242, User: "alice", App: "web", State: "active", BackendType: "client backend", BackendStart: now.Add(-time.Hour)},
				QueryStart:   now.Add(-time.Minute), QueryText: "SELECT 1",
			})
			Expect(err).NotTo(HaveOccurred())
			app.killer.Request(req, func(o views.KillOutcome) { out = &o })
		})
		return out
	}
	state := func() (modal bool, view string, prompt bool) {
		onUI(func() { modal, view, prompt = app.modalOpen, app.activeView, app.promptActive })
		return
	}

	It("keeps global keys from leaking through an open dialog, and dismisses on Enter at the default", func() {
		start(false)
		Expect(request()).To(BeNil()) // no outcome yet: the dialog is waiting
		modal, view, _ := state()
		Expect(modal).To(BeTrue())

		// Keys that mean something else outside the dialog: command prompt,
		// view switches, quit, filter, help.
		for _, r := range []rune{':', '/', '2', '3', 'q', '?'} {
			inject(r)
		}
		injectKey(tcell.KeyTab)
		injectKey(tcell.KeyTab) // back to the default button
		Consistently(func() bool {
			m, v, p := state()
			return m && v == view && !p
		}).WithTimeout(500 * time.Millisecond).Should(BeTrue())
		select {
		case <-end:
			Fail("the application quit while the dialog was open")
		default:
		}

		injectKey(tcell.KeyEnter) // the default is No
		Eventually(func() bool { m, _, _ := state(); return !m }).WithTimeout(5 * time.Second).Should(BeTrue())
		_, v, _ := state()
		Expect(v).To(Equal(view))
	})

	It("dismisses on Esc and n", func() {
		start(false)
		for _, k := range []func(){func() { injectKey(tcell.KeyEscape) }, func() { inject('n') }} {
			request()
			Eventually(func() bool { m, _, _ := state(); return m }).Should(BeTrue())
			k()
			Eventually(func() bool { m, _, _ := state(); return !m }).WithTimeout(5 * time.Second).Should(BeTrue())
		}
	})

	It("passes readonly from the database to the kill path: refused, no dialog", func() {
		start(true)
		out := request()
		Expect(out).NotTo(BeNil())
		Expect(out.Kind).To(Equal(views.KillReadOnly))
		modal, _, _ := state()
		Expect(modal).To(BeFalse())
	})
})
