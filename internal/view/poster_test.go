package view

import (
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"
	"github.com/rivo/tview"
)

var _ = Describe("poster", func() {
	var (
		app  *tview.Application
		p    *poster
		done chan struct{}
	)

	BeforeEach(func() {
		app = tview.NewApplication()
		app.SetScreen(tcell.NewSimulationScreen("UTF-8"))
		app.SetRoot(tview.NewBox(), true)
		p = newPoster(app)
		done = make(chan struct{})
		go func() {
			defer close(done)
			_ = app.Run()
		}()
		app.QueueUpdate(func() {}) // returns once the loop serves updates
	})

	AfterEach(func() {
		app.Stop()
		Eventually(done).Should(BeClosed())
	})

	It("runs a hand-off on the loop and returns after it ran", func() {
		var ran atomic.Bool
		p.QueueUpdateDraw(func() { ran.Store(true) })
		Expect(ran.Load()).To(BeTrue())
	})

	It("turns a hand-off after close into a no-op instead of waiting", func() {
		p.close()
		var ran atomic.Bool
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			p.QueueUpdate(func() { ran.Store(true) })
			p.QueueUpdateDraw(func() { ran.Store(true) })
		}()
		Eventually(returned).Should(BeClosed())
		Expect(ran.Load()).To(BeFalse())
	})

	It("waits for hand-offs in flight while the loop still runs, and releases every poster", func() {
		ids := gleak.Goroutines()
		release := make(chan struct{})
		var finished atomic.Int32
		// The loop is busy with the first hand-off, so the others queue behind it.
		const posters = 5
		for i := 0; i < posters; i++ {
			go func() {
				p.QueueUpdate(func() { <-release })
				finished.Add(1)
			}()
		}
		time.Sleep(50 * time.Millisecond) // let them enter

		quit := make(chan struct{})
		go func() { defer close(quit); p.closeAndWait() }()
		Consistently(quit, 100*time.Millisecond).ShouldNot(BeClosed(), "in-flight hand-offs are still pending")
		close(release)
		Eventually(quit).Should(BeClosed())
		Expect(finished.Load()).To(BeNumerically("==", posters))
		Eventually(gleak.Goroutines).ShouldNot(gleak.HaveLeaked(ids, gleak.IgnoringTopFunction("github.com/gdamore/tcell/v2.(*simscreen).SetSize")))
	})
})
