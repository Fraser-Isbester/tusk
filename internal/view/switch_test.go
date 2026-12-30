package view

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/view/cmd"
)

var _ = Describe("command parsing", func() {
	r := cmd.NewRegistry()

	DescribeTable("switch commands",
		func(in string, kind cmd.Kind, arg string) {
			got := r.Parse(in)
			Expect(got.Kind).To(Equal(kind))
			Expect(got.Arg).To(Equal(arg))
		},
		Entry("profile", "profile", cmd.KindProfile, ""),
		Entry("ctx", "ctx", cmd.KindProfile, ""),
		Entry("profile with name", "profile Prod-East", cmd.KindProfile, "Prod-East"),
		Entry("ctx with name, extra spaces", "  ctx   staging ", cmd.KindProfile, "staging"),
		Entry("uppercase command word", "PROFILE dev", cmd.KindProfile, "dev"),
		Entry("db", "db", cmd.KindDatabase, ""),
		Entry("database with name", "database Orders", cmd.KindDatabase, "Orders"),
		Entry("databases is still the view", "databases", cmd.KindView, ""),
		Entry("dbs is still the view", "dbs", cmd.KindView, ""),
		Entry("unknown", "nonsense", cmd.KindNone, ""),
		Entry("view word with arguments", "queries now", cmd.KindNone, ""),
	)

	It("keeps the databases view reachable", func() {
		Expect(r.Parse("databases")).To(Equal(cmd.Parsed{Kind: cmd.KindView, View: "databases"}))
	})
})

// events is an ordered, concurrency-safe log.
type events struct {
	mu sync.Mutex
	l  []string
}

func (e *events) add(s string) { e.mu.Lock(); e.l = append(e.l, s); e.mu.Unlock() }
func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.l)
}
func (e *events) index(s string) int { return slices.Index(e.all(), s) }

// world is a running App over a simulation screen with two profiles, each
// backed by its own fake server.
type world struct {
	ev     *events
	a      *App
	screen tcell.SimulationScreen
	done   chan error
	srcs   map[string]*clienttest.Fake
	mkSess func(name, database string) *session.Session

	// readonly marks profiles whose sessions are readonly (profile and pool,
	// as Opener.Open builds them).
	readonly map[string]bool

	openErr   error                // when set, the next open fails with it
	openBlock chan struct{}        // when set, open waits for this or ctx
	opened    chan context.Context // receives the ctx of each open
}

func newWorld(opts ...func(*world)) *world {
	w := &world{ev: &events{}, srcs: map[string]*clienttest.Fake{}, opened: make(chan context.Context, 8), done: make(chan error, 1)}
	for _, o := range opts {
		o(w)
	}
	started := time.Now().Add(-time.Hour)
	mkSrc := func(name string, pid int) {
		f := &clienttest.Fake{Name: name, Databases: []string{"orders", "postgres"}, ReadOnlySource: w.readonly[name]}
		f.Queries = []client.Query{{
			ResourceBase: client.ResourceBase{PID: pid, State: "active", App: name, User: "app", BackendType: "client backend", BackendStart: started},
			QueryStart:   started.Add(time.Minute), QueryText: "select " + name,
		}}
		w.srcs[name] = f
	}
	mkSrc("alpha", 101)
	mkSrc("beta", 202)
	w.mkSess = func(name, database string) *session.Session {
		src := w.srcs[name]
		built, err := rules.BuildRules([]rules.RuleConfig{{Name: "r-" + name, Resource: "query", When: "true", Action: "log", DryRun: true}}, true)
		Expect(err).NotTo(HaveOccurred())
		noConfirm := false
		return session.New(session.Parts{
			Name: name, ConnUser: "u-" + name, Database: database, Source: src,
			Profile: config.Profile{Database: database, Readonly: w.readonly[name], ConfirmKills: &noConfirm},
			// No protect: limits that need role data the fakes do not have.
			Safety: &rules.Safety{},
			Rules:  built, Refresh: config.MinRefreshInterval,
			CloseDB:     func() { w.ev.add("close-db:" + name + "/" + database) },
			CloseTunnel: func() error { w.ev.add("close-tunnel:" + name + "/" + database); return nil },
		})
	}
	cfg := &config.Config{Profiles: map[string]config.Profile{
		"alpha": {Host: "alpha.example", Database: "orders", Password: "s3cret"},
		"beta":  {Host: "beta.example", Database: "orders"},
	}}
	open := func(ctx context.Context, spec session.Spec) (*session.Session, error) {
		w.ev.add("open:" + spec.Name + "/" + spec.Database)
		w.opened <- ctx
		if w.openBlock != nil {
			select {
			case <-w.openBlock:
			case <-ctx.Done():
				w.ev.add("open-canceled")
				return nil, ctx.Err()
			}
		}
		if w.openErr != nil {
			return nil, w.openErr
		}
		return w.mkSess(spec.Name, spec.Database), nil
	}
	w.a = NewApp(w.mkSess("alpha", "orders"), cfg, WithOpener(open))
	w.screen = tcell.NewSimulationScreen("")
	Expect(w.screen.Init()).To(Succeed())
	w.screen.SetSize(140, 40)
	w.a.app.SetScreen(w.screen)
	go func() { defer GinkgoRecover(); w.done <- w.a.Run() }()
	return w
}

// onUI runs f on the event loop and waits for it.
func (w *world) onUI(f func()) { w.a.app.QueueUpdate(f) }

func (w *world) ui(f func() any) any {
	var out any
	w.a.app.QueueUpdate(func() { out = f() })
	return out
}

func (w *world) session() string {
	return w.ui(func() any { return w.a.sess.Name + "/" + w.a.sess.Database }).(string)
}

func (w *world) queryPIDs() []int {
	return w.ui(func() any {
		var pids []int
		tbl := w.a.viewMap["queries"].Table()
		for r := 1; r < tbl.GetRowCount(); r++ {
			var pid int
			for _, c := range tbl.GetCell(r, 0).Text {
				if c >= '0' && c <= '9' {
					pid = pid*10 + int(c-'0')
				}
			}
			pids = append(pids, pid)
		}
		return pids
	}).([]int)
}

func (w *world) stop() {
	w.a.requestQuit()
	Eventually(w.done, 5*time.Second).Should(Receive(Succeed()))
}

func (w *world) run(text string) { w.onUI(func() { w.a.runCommand(text) }) }

var _ = Describe("switching session", func() {
	var w *world

	BeforeEach(func() {
		w = newWorld()
		Eventually(w.queryPIDs).Should(ContainElement(101))
	})
	AfterEach(func() {
		w.stop()
	})

	It("replaces the session: new data, closed old session ordered db then tunnel, after the new one opened", func() {
		w.run("profile beta")

		Eventually(w.session).Should(Equal("beta/"))
		Eventually(w.queryPIDs).Should(ConsistOf(202))
		Eventually(func() int { return w.ev.index("close-tunnel:alpha/orders") }).Should(BeNumerically(">=", 0))

		open, cdb, ctun := w.ev.index("open:beta/"), w.ev.index("close-db:alpha/orders"), w.ev.index("close-tunnel:alpha/orders")
		Expect(open).To(BeNumerically(">=", 0))
		Expect(open).To(BeNumerically("<", cdb), "the new session is built before the old one is closed")
		Expect(cdb).To(BeNumerically("<", ctun), "the tunnel closes after the pool")
		Expect(w.ev.all()).NotTo(ContainElement(ContainSubstring("close-db:beta")))
	})

	It("shows the new profile and database in the header", func() {
		w.run("profile beta")
		Eventually(func() string { return w.ui(func() any { return w.a.header.GetText(true) }).(string) }).Should(ContainSubstring("beta"))
		Expect(w.ui(func() any { return w.a.header.GetText(true) })).NotTo(ContainSubstring("alpha"))
	})

	It("does not carry the engine, its violations or the display state across", func() {
		var oldEngine *rules.Engine
		w.onUI(func() { oldEngine = w.a.engine })
		Eventually(func() int { return len(oldEngine.RecentViolations()) }).Should(BeNumerically(">", 0))
		w.onUI(func() { w.a.refresher.SetPaused(true) })

		w.run("profile beta")
		Eventually(w.session).Should(Equal("beta/"))

		var eng *rules.Engine
		var paused bool
		var names []string
		w.onUI(func() {
			eng, paused = w.a.engine, w.a.refresher.Paused()
			for _, r := range eng.Rules() {
				names = append(names, r.Name)
			}
		})
		Expect(eng).NotTo(BeIdenticalTo(oldEngine))
		Expect(names).To(Equal([]string{"r-beta"}))
		Expect(paused).To(BeFalse())
		for _, v := range eng.RecentViolations() {
			Expect(v.RuleName).To(Equal("r-beta"))
		}
	})

	It("dismisses open dialogs and detail pages instead of retargeting them", func() {
		w.onUI(func() { w.a.showMessage("Terminate?", "pid 101") })
		Expect(w.ui(func() any { return w.a.pages.HasPage("message-detail") })).To(BeTrue())

		w.run("profile beta")
		Eventually(w.session).Should(Equal("beta/"))
		Expect(w.ui(func() any { return w.a.pages.HasPage("message-detail") })).To(BeFalse())
		Expect(w.ui(func() any { return w.a.activeView })).To(Equal("queries"))
		Expect(w.ui(func() any { return len(w.a.viewStack) })).To(Equal(0))
	})

	It("leaves the old session fully usable when the connection fails, and says why", func() {
		w.openErr = errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
		w.run("profile beta")

		Eventually(func() any { return w.ui(func() any { return w.a.pages.HasPage("message-detail") }) }).Should(BeTrue())
		Expect(w.ui(func() any { return w.a.pages.HasPage(connectingPage) })).To(BeFalse())
		Expect(w.session()).To(Equal("alpha/orders"))
		Expect(w.queryPIDs()).To(ConsistOf(101))
		Consistently(w.ev.all, 300*time.Millisecond).ShouldNot(ContainElement(ContainSubstring("close-")))
		// The old session keeps polling.
		w.srcs["alpha"].Queries = append(w.srcs["alpha"].Queries[:0:0], client.Query{ResourceBase: client.ResourceBase{PID: 103, State: "active"}})
		w.onUI(func() { w.a.refresher.Refresh() })
		Eventually(w.queryPIDs).Should(ContainElement(103))
	})

	It("cancels a connection in progress and keeps the old session", func() {
		w.openBlock = make(chan struct{})
		w.run("db postgres")
		var ctx context.Context
		Eventually(w.opened).Should(Receive(&ctx))
		Eventually(func() any { return w.ui(func() any { return w.a.pages.HasPage(connectingPage) }) }).Should(BeTrue())

		w.screen.InjectKey(tcell.KeyEscape, 0, tcell.ModNone)

		Eventually(ctx.Done()).Should(BeClosed())
		Eventually(w.ev.all).Should(ContainElement("open-canceled"))
		Eventually(func() any { return w.ui(func() any { return w.a.pages.HasPage(connectingPage) }) }).Should(BeFalse())
		Expect(w.session()).To(Equal("alpha/orders"))
		Expect(w.ev.all()).NotTo(ContainElement(ContainSubstring("close-")))
	})

	It("switches database with the profile's rules following it", func() {
		w.run("db postgres")
		Eventually(w.session).Should(Equal("alpha/postgres"))
		Expect(w.ev.all()).To(ContainElement("open:alpha/postgres"))
		var names []string
		w.onUI(func() {
			for _, r := range w.a.engine.Rules() {
				names = append(names, r.Name)
			}
		})
		Expect(names).To(Equal([]string{"r-alpha"}))
		Eventually(func() string { return w.ui(func() any { return w.a.header.GetText(true) }).(string) }).Should(ContainSubstring("postgres"))
	})

	It("refuses to switch to where it already is", func() {
		w.run("profile alpha")
		w.run("db orders")
		Consistently(w.ev.all, 200*time.Millisecond).ShouldNot(ContainElement(ContainSubstring("open:")))
	})

	It("lists profiles with their endpoints, never credentials, current one marked", func() {
		w.run("profile")
		Eventually(func() any { return w.ui(func() any { return w.a.pages.HasPage(profilePickerPage) }) }).Should(BeTrue())
		w.a.app.QueueUpdateDraw(func() {})
		var text string
		Eventually(func() string {
			cells, width, height := w.screen.GetContents()
			text = ""
			for i := 0; i < width*height; i++ {
				text += string(cells[i].Runes)
			}
			return text
		}).Should(ContainSubstring("alpha.example:5432/orders"))
		Expect(text).To(ContainSubstring("beta.example:5432/orders"))
		Expect(text).To(ContainSubstring("●"))
		Expect(text).NotTo(ContainSubstring("s3cret"))
	})

	It("picks a database from the list on the server", func() {
		w.run("db")
		Eventually(func() any { return w.ui(func() any { return w.a.pages.HasPage(databasePickerPage) }) }).Should(BeTrue())
		w.screen.InjectKey(tcell.KeyDown, 0, tcell.ModNone)
		w.screen.InjectKey(tcell.KeyEnter, 0, tcell.ModNone)
		Eventually(w.session).Should(Equal("alpha/postgres"))
	})

})

var _ = Describe("command bar completion", func() {
	var a *App
	BeforeEach(func() {
		cfg := &config.Config{Profiles: map[string]config.Profile{"dev": {}, "prod": {}, "Prod-East": {}}}
		a = NewApp(testSession("dev", ""), cfg)
	})

	It("offers profile names after :profile and :ctx", func() {
		Expect(a.completions("profile pr")).To(ConsistOf("profile prod", "profile Prod-East"))
		Expect(a.completions("ctx d")).To(ConsistOf("ctx dev"))
		Expect(a.completions("profile ")).To(HaveLen(3))
	})

	It("offers database names after :db once they are known", func() {
		a.setDBNames([]string{"orders", "postgres"})
		Expect(a.completions("db o")).To(ConsistOf("db orders"))
		Expect(a.completions("database p")).To(ConsistOf("database postgres"))
	})

	It("offers nothing for views, a bare command word or a complete name", func() {
		a.setDBNames([]string{"orders"})
		Expect(a.completions("queries")).To(BeEmpty())
		Expect(a.completions("profile")).To(BeEmpty())
		Expect(a.completions("profile dev")).To(BeEmpty())
		Expect(a.completions("db orders")).To(BeEmpty())
		Expect(a.completions("")).To(BeEmpty())
	})
})

var _ = Describe("switching: goroutines", func() {
	It("leaves none of the old session or the app behind", func() {
		ids := gleak.Goroutines()
		w := newWorld()
		Eventually(w.queryPIDs).Should(ContainElement(101))
		w.run("profile beta")
		Eventually(w.session).Should(Equal("beta/"))
		w.run("db postgres")
		Eventually(w.session).Should(Equal("beta/postgres"))
		w.stop()
		Expect(w.ev.all()).To(ContainElement("close-tunnel:beta/postgres"))
		Eventually(gleak.Goroutines, 5*time.Second).ShouldNot(gleak.HaveLeaked(ids,
			gleak.IgnoringTopFunction("github.com/gdamore/tcell/v2.(*simscreen).SetSize"),
		))
	})
})

// Cancel and terminate belong to the session: after a switch, t on the list
// signals the new server under the new profile's readonly setting, never the
// old one's.
var _ = Describe("killing after a switch", func() {
	pressT := func(w *world) {
		w.onUI(func() {
			tbl := w.a.viewMap["queries"].Table()
			tbl.Select(1, 0)
			tbl.GetInputCapture()(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
		})
	}

	It("refuses on a readonly profile switched to from a writable one", func() {
		w := newWorld(func(w *world) { w.readonly = map[string]bool{"beta": true} })
		DeferCleanup(w.stop)
		Eventually(w.queryPIDs).Should(ContainElement(101))

		w.run("profile beta")
		Eventually(w.queryPIDs).Should(ConsistOf(202))
		Expect(w.ui(func() any { return w.a.readonly })).To(BeTrue())

		pressT(w)
		Consistently(func() []int { return append(w.srcs["alpha"].EndedBackends(), w.srcs["beta"].EndedBackends()...) }).
			WithTimeout(500 * time.Millisecond).Should(BeEmpty())
	})

	It("signals the new server, not the old one, on a writable profile switched to from a readonly one", func() {
		w := newWorld(func(w *world) { w.readonly = map[string]bool{"alpha": true} })
		DeferCleanup(w.stop)
		Eventually(w.queryPIDs).Should(ContainElement(101))
		Expect(w.ui(func() any { return w.a.readonly })).To(BeTrue())

		w.run("profile beta")
		Eventually(w.queryPIDs).Should(ConsistOf(202))
		Expect(w.ui(func() any { return w.a.readonly })).To(BeFalse())

		pressT(w)
		Eventually(w.srcs["beta"].EndedBackends).Should(Equal([]int{202}))
		Expect(w.srcs["alpha"].EndedBackends()).To(BeEmpty())
	})
})
