package view

import (
	"context"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// press delivers a rune key through the application's global input handler,
// exactly as tview does before the focused widget sees it. A nil result means
// the key was consumed globally; otherwise it would reach the focused widget.
func press(a *App, r rune) *tcell.EventKey {
	GinkgoHelper()
	return a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
}

func statusText(a *App) string { return a.status.GetText(true) }

var _ = Describe("pause and refresh keys", func() {
	var a *App

	BeforeEach(func() {
		a = NewApp(testSession("test", ""), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
	})

	It("starts running and advertises pause", func() {
		Expect(a.refresher.Paused()).To(BeFalse())
		Expect(statusText(a)).To(ContainSubstring("<p>pause"))
		Expect(statusText(a)).NotTo(ContainSubstring("PAUSED"))
	})

	It("p pauses: state, badge and the resume hint", func() {
		Expect(press(a, 'p')).To(BeNil())

		Expect(a.refresher.Paused()).To(BeTrue())
		Expect(statusText(a)).To(ContainSubstring("PAUSED 0s"))
		Expect(statusText(a)).To(ContainSubstring("<p>resume"))
		Expect(statusText(a)).NotTo(ContainSubstring("<p>pause"))
		Expect(a.header.GetText(true)).To(ContainSubstring("PAUSED"))
	})

	It("p again resumes and clears the badge", func() {
		press(a, 'p')
		press(a, 'p')

		Expect(a.refresher.Paused()).To(BeFalse())
		Expect(statusText(a)).To(ContainSubstring("<p>pause"))
		Expect(statusText(a)).NotTo(ContainSubstring("PAUSED"))
		Expect(a.header.GetText(true)).NotTo(ContainSubstring("PAUSED"))
	})

	It("r requests a one-shot refresh, running or paused, without changing the pause", func() {
		refreshes := 0
		a.refresher.OnRefresh(func() { refreshes++ })

		Expect(press(a, 'r')).To(BeNil())
		Expect(refreshes).To(Equal(1))

		press(a, 'p')
		refreshes = 0
		Expect(press(a, 'r')).To(BeNil())
		Expect(refreshes).To(Equal(1))
		Expect(a.refresher.Paused()).To(BeTrue())
	})

	It("advertises the refresh key", func() {
		Expect(statusText(a)).To(ContainSubstring("<r>refresh"))
	})

	It("keeps p and r active in detail pages", func() {
		a.showDetail("help-detail", a.header)
		Expect(press(a, 'p')).To(BeNil())
		Expect(a.refresher.Paused()).To(BeTrue())
	})

	Describe("while a text input has focus", func() {
		inert := func() {
			GinkgoHelper()
			for _, r := range []rune{'p', 'r', 'h', '?', 'q', ':', '/'} {
				Expect(press(a, r)).NotTo(BeNil(), "%q must reach the input", r)
			}
			Expect(a.refresher.Paused()).To(BeFalse())
		}

		It("is inert in the filter input", func() {
			a.showFilter()
			inert()
		})

		It("is inert in the command prompt", func() {
			a.showPrompt("command")
			inert()
		})

		It("is inert in the rule form", func() {
			cfg := &config.Config{Profiles: map[string]config.Profile{"dev": {}}}
			a = NewApp(testSession("dev", ""), cfg)
			// No event loop runs here, so the form's debounced preview would
			// wait on it forever and leak into later specs.
			a.ui.close()
			DeferCleanup(func() {
				for _, v := range a.viewMap {
					v.Stop()
				}
			})
			a.showRuleForm(nil)
			Expect(a.activeView).To(Equal("rule-form-detail"))
			inert()
		})
	})

	It("acts again once the filter closes", func() {
		a.showFilter()
		a.hideFilter()
		Expect(press(a, 'p')).To(BeNil())
		Expect(a.refresher.Paused()).To(BeTrue())
	})
})

var _ = Describe("formatAge", func() {
	DescribeTable("renders compactly",
		func(d time.Duration, want string) { Expect(formatAge(d)).To(Equal(want)) },
		Entry("zero", time.Duration(0), "0s"),
		Entry("seconds", 12*time.Second, "12s"),
		Entry("rounds", 12600*time.Millisecond, "13s"),
		Entry("minutes", 3*time.Minute+5*time.Second, "3m05s"),
		Entry("hours", time.Hour+2*time.Minute, "1h02m"),
	)
})

// stubSource serves one active query forever, counting fetches.
type stubSource struct {
	clienttest.Fake
	mu      sync.Mutex
	fetches int
}

func (s *stubSource) GetActiveQueries(context.Context) ([]client.Query, error) {
	s.mu.Lock()
	s.fetches++
	s.mu.Unlock()
	return []client.Query{{ResourceBase: client.ResourceBase{PID: 7, State: "active"}}}, nil
}
func (s *stubSource) GetTransactions(context.Context) ([]client.Transaction, error) { return nil, nil }
func (s *stubSource) GetLocks(context.Context) ([]client.Lock, error)               { return nil, nil }

// Pausing freezes what the views are shown; it must not stop enforcement. The
// rules engine and history read the raw poller, the views read the Display.
var _ = Describe("rules evaluation while paused", func() {
	It("keeps evaluating while the display is frozen", func() {
		const wait = 2 * time.Second
		built, err := rules.BuildRules([]rules.RuleConfig{
			{Name: "everything", Resource: "query", When: "true", Action: "log"},
		}, false)
		Expect(err).NotTo(HaveOccurred())
		src := &stubSource{}
		sess := testSessionWith(func(p *session.Parts) {
			p.Source = src
			p.Rules = built
			p.Refresh = time.Hour
		})
		a := NewApp(sess, nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})

		// What App.Run starts: the session (poller, history, engine) and the
		// display relay the views read.
		sess.Start()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		DeferCleanup(func() { cancel(); wg.Wait(); _ = sess.Close() })
		wg.Add(1)
		go func() { defer wg.Done(); a.display.Run(ctx) }()

		events := func() int {
			vs := sess.Engine().RecentViolations()
			if len(vs) == 0 {
				return 0
			}
			return len(vs[0].Events)
		}
		Eventually(events).WithTimeout(wait).Should(BeNumerically(">", 0))
		var shown watch.Snapshot
		Eventually(func() bool { var ok bool; shown, ok = a.display.Latest(); return ok }).WithTimeout(wait).Should(BeTrue())

		press(a, 'p')
		before := events()
		sess.Poller.Refresh() // what a poller tick does while the screen is paused
		Eventually(events).WithTimeout(wait).Should(BeNumerically(">", before), "enforcement continued")

		now, _ := a.display.Latest()
		Expect(now.At).To(Equal(shown.At), "the display stayed frozen")

		press(a, 'r')
		Eventually(func() time.Time { s, _ := a.display.Latest(); return s.At }).WithTimeout(wait).Should(BeTemporally(">", shown.At))
		Expect(a.refresher.Paused()).To(BeTrue())
	})
})
