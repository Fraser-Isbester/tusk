package tui

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/demo"
)

// demoWorld is the whole TUI over the simulated server, on a simulation screen.
type demoWorld struct {
	a      *App
	sim    *demo.Sim
	screen tcell.SimulationScreen
	done   chan error
}

func newDemoWorld(opts ...Option) *demoWorld {
	sess, err := demo.NewSession(1, 500*time.Millisecond)
	Expect(err).NotTo(HaveOccurred())
	w := &demoWorld{sim: sess.Source.(*demo.Sim), done: make(chan error, 1)}
	w.a = NewApp(sess, nil, opts...)
	w.screen = tcell.NewSimulationScreen("")
	Expect(w.screen.Init()).To(Succeed())
	w.screen.SetSize(170, 45)
	w.a.app.SetScreen(w.screen)
	go func() { defer GinkgoRecover(); w.done <- w.a.Run() }()
	return w
}

func (w *demoWorld) stop() {
	w.a.requestQuit()
	Eventually(w.done, 5*time.Second).Should(Receive(Succeed()))
}

func (w *demoWorld) onUI(f func()) { w.a.app.QueueUpdate(f) }

func (w *demoWorld) text() string {
	// Read the screen on the UI goroutine, the only one that draws to it.
	var b strings.Builder
	w.a.app.QueueUpdate(func() {
		cells, width, height := w.screen.GetContents()
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				c := cells[y*width+x]
				if len(c.Runes) == 0 {
					b.WriteRune(' ')
					continue
				}
				b.WriteString(string(c.Runes))
			}
			b.WriteByte('\n')
		}
	})
	return b.String()
}

var _ = Describe("the demo", func() {
	var w *demoWorld

	BeforeEach(func() { w = newDemoWorld() })
	AfterEach(func() { w.stop() })

	It("badges the header and the status bar as DEMO", func() {
		Eventually(w.text).Should(ContainSubstring("DEMO"))
		w.onUI(func() {
			Expect(w.a.header.GetText(true)).To(ContainSubstring("DEMO"))
			Expect(w.a.status.GetText(true)).To(ContainSubstring("DEMO"))
		})
	})

	It("repaints the header's key hints on navigation, not on the next poll", func() {
		// Everything happens in one UI callback, so no poll can repaint between.
		w.onUI(func() {
			header := func() string { return w.a.header.GetText(true) }
			w.a.switchView("queries")
			Expect(header()).To(ContainSubstring("cancel"))
			w.a.switchView("rules")
			Expect(header()).NotTo(ContainSubstring("cancel"))
			Expect(header()).To(ContainSubstring("edit"))

			w.a.showMessage("Title", "text")
			Expect(header()).NotTo(ContainSubstring("edit"))
			w.a.popDetail("message-detail")
			Expect(header()).To(ContainSubstring("edit"))
		})
	})

	// Each view opens, fetches from the simulation and shows its data, with the
	// connection reported healthy: no view needs a real server.
	DescribeTable("renders every view from the simulation",
		func(view, marker string) {
			w.onUI(func() { w.a.switchView(view) })
			Eventually(w.text, 5*time.Second).Should(ContainSubstring(marker))
			text := w.text()
			Expect(text).NotTo(ContainSubstring("DISCONNECTED"))
			Expect(text).NotTo(ContainSubstring("DEGRADED"))
			Expect(text).NotTo(ContainSubstring("failed"))
			Expect(text).NotTo(ContainSubstring("unavailable"))
		},
		Entry("queries", "queries", "metabase"),
		Entry("transactions", "transactions", "billing-worker"),
		Entry("sessions", "sessions", "metabase"),
		Entry("tables", "tables", "order_items"),
		Entry("locks", "locks", "4302"),
		Entry("blocking", "blocking", "4301"),
		Entry("indexes", "indexes", "accounts_pkey"),
		Entry("slow", "slow", "customers"),
		Entry("databases", "databases", "analytics"),
		Entry("roles", "roles", "replicator"),
		Entry("replication", "replication", "standby-east"),
		Entry("maintenance", "maintenance", "scanning heap"),
		Entry("rules", "rules", "idle-in-txn-20s"),
		Entry("violations", "violations", "violations"),
	)

	It("shows the violations the dry-run rules record", func() {
		w.onUI(func() { w.a.switchView("violations") })
		// The holder's transaction passes 20s some ten virtual seconds in.
		Eventually(w.text, 20*time.Second).Should(ContainSubstring("idle-in-txn-20s"))
	})

	It("terminates the blocker on the simulation and the chain moves on", func() {
		w.onUI(func() { w.a.switchView("transactions") })
		Eventually(w.text, 5*time.Second).Should(ContainSubstring("billing-worker"))

		// The holder is the oldest transaction, so the first row.
		w.screen.InjectKey(tcell.KeyRune, 't', tcell.ModNone)
		// Terminate asks first (confirm_kills defaults to on); y confirms.
		Eventually(w.text, 5*time.Second).Should(ContainSubstring("Terminate"))
		w.screen.InjectKey(tcell.KeyRune, 'y', tcell.ModNone)
		Eventually(w.sim.Terminated).Should(Equal(1))

		w.onUI(func() { w.a.switchView("blocking") })
		Eventually(func() string { return w.text() }, 8*time.Second).ShouldNot(ContainSubstring("billing-worker"))
	})

	It("plans a statement from the simulation with e, without a confirmation", func() {
		w.onUI(func() { w.a.switchView("slow") })
		Eventually(w.text, 5*time.Second).Should(ContainSubstring("customers"))
		w.screen.InjectKey(tcell.KeyRune, 'e', tcell.ModNone)
		Eventually(w.text, 5*time.Second).Should(ContainSubstring("Scan"))
	})

	It("does not switch profile or database", func() {
		w.onUI(func() { w.a.runCommand("profile other") })
		Eventually(func() bool {
			var has bool
			w.onUI(func() { has = w.a.pages.HasPage("message-detail") })
			return has
		}).Should(BeTrue())
		// The page exists before the screen is redrawn, so wait for the draw.
		Eventually(w.text).Should(ContainSubstring("Not available"))
	})
})

var _ = Describe("keys during the startup splash", func() {
	var w *demoWorld
	splashUp := func() (up bool) {
		w.onUI(func() { up = w.a.splashActive })
		return up
	}

	BeforeEach(func() {
		w = newDemoWorld(WithSplash("test", time.Hour))
		Expect(splashUp()).To(BeTrue())
	})

	It("quits on the first Ctrl-C", func() {
		w.screen.InjectKey(tcell.KeyCtrlC, 0, tcell.ModCtrl)
		Eventually(w.done, 5*time.Second).Should(Receive(Succeed()))
	})

	It("only dismisses the splash on any other key", func() {
		DeferCleanup(func() { w.stop() })
		w.screen.InjectKey(tcell.KeyRune, 'p', tcell.ModNone)
		Eventually(splashUp).Should(BeFalse())
		w.onUI(func() { Expect(w.a.refresher.Paused()).To(BeFalse()) })
	})
})
