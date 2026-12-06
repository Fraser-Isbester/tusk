package views

import (
	"context"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/db/dbtest"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/refresh/refreshtest"
)

// A polling view takes its cadence and pause state from the shared Refresher:
// it fetches once on Start, then only when the Refresher ticks.
var _ = Describe("Connections refresh", func() {
	var (
		r       *refresh.Refresher
		timers  *refreshtest.Timers
		v       *Connections
		app     *tview.Application
		fetched chan struct{}
	)
	const wait = 2 * time.Second

	BeforeEach(func() {
		r, timers = refreshtest.New(2 * time.Second)
		v = NewConnectionsView(&dbtest.Fake{}, r)
		fetched = make(chan struct{}, 16)
		v.fetch = func(context.Context) ([]db.ConnectionGroup, error) {
			fetched <- struct{}{}
			return nil, nil
		}
		// Refreshes redraw through the application, so it has to be running.
		app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		app.SetRoot(v.Table(), true)
		appDone := make(chan struct{})
		go func() { defer close(appDone); _ = app.Run() }()
		DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone })

		v.Start(app)
		Eventually(fetched).WithTimeout(wait).Should(Receive(), "initial load")
	})

	It("is a fast view: its ticker follows the interval exactly", func() {
		Expect(timers.Count()).To(Equal(1))
		Expect(timers.Period(0)).To(Equal(2 * time.Second))
	})

	It("fetches on every tick while running", func() {
		timers.Fire(0)
		Eventually(fetched).WithTimeout(wait).Should(Receive())
	})

	It("does not refetch while paused", func() {
		r.SetPaused(true)
		timers.FirePaused(0)
		Expect(fetched).NotTo(Receive())
	})

	It("refetches immediately on resume", func() {
		r.SetPaused(true)
		r.SetPaused(false)
		Eventually(fetched).WithTimeout(wait).Should(Receive())
	})

	It("a one-shot refresh fetches while paused and stays paused", func() {
		r.SetPaused(true)
		r.Refresh()
		Eventually(fetched).WithTimeout(wait).Should(Receive())
		Expect(r.Paused()).To(BeTrue())
		timers.FirePaused(0)
		Expect(fetched).NotTo(Receive())
	})

	It("a second Start replaces the live ticker", func() {
		v.Start(app)
		Eventually(fetched).WithTimeout(wait).Should(Receive(), "initial load of the second loop")
		Expect(timers.Count()).To(Equal(2))
		r.Refresh()
		Eventually(fetched).WithTimeout(wait).Should(Receive())
		Expect(fetched).NotTo(Receive(), "the first loop is gone, so one fetch per refresh")
	})
})
