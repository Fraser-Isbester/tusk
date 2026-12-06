package tui

import (
	"context"
	"sync"
	"time"

	"errors"

	"github.com/gdamore/tcell/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// fakeExplainer records requests and answers from fields. A non-nil gate holds
// the answer back until closed, or until the request's context ends.
type fakeExplainer struct {
	mu       sync.Mutex
	reqs     []db.ExplainRequest
	res      *db.ExplainResult
	err      error
	gate     chan struct{}
	canceled chan struct{}

	privileged bool  // what the role probe answers
	probeErr   error // when set, the probe fails
	probes     int
}

func (f *fakeExplainer) ExplainPrivileged(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probes++
	if f.probeErr != nil {
		return true, f.probeErr
	}
	return f.privileged, nil
}

func (f *fakeExplainer) probeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probes
}

func (f *fakeExplainer) Explain(ctx context.Context, req db.ExplainRequest) (*db.ExplainResult, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	gate, canceled := f.gate, f.canceled
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			if canceled != nil {
				close(canceled)
			}
			return nil, ctx.Err()
		}
	}
	return f.res, f.err
}

func (f *fakeExplainer) requests() []db.ExplainRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]db.ExplainRequest(nil), f.reqs...)
}

const fakePlan = "Seq Scan on orders  (cost=0.00..1.20 rows=20 width=36)\n  Filter: (id = $1)"

func goodResult() *db.ExplainResult {
	return &db.ExplainResult{
		Plan: fakePlan, Statement: "SELECT * FROM orders WHERE id = $1", Generic: true,
		Database: "shop", Role: "tusk", SearchPath: `"$user", public`, ServerVersion: 160004,
	}
}

// explainPlanText is the plan pane of the explain page.
func explainPlanText(a *App) string {
	var s string
	onLoop(a, func() {
		if d, ok := a.pages.GetPage(explainPage).(*views.DetailView); ok {
			s = d.GetItem(1).(*tview.TextView).GetText(true)
		}
	})
	return s
}

var _ = Describe("explain key", func() {
	var (
		a  *App
		ex *fakeExplainer
	)

	BeforeEach(func() {
		ex = &fakeExplainer{res: goodResult()}
		clip := &fakeClipboard{}
		a = NewApp(testSession("test", ""), nil, WithExplainer(ex), WithClipboard(clip))
		rows := []db.SlowQuery{{QueryID: 7, Query: slowSQL, Database: "shop", User: "alice", Calls: 3}}
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return rows, nil })
		a.viewMap["databases"].(*views.Databases).SetFetch(func(context.Context) ([]db.DatabaseInfo, error) { return nil, nil })
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		runApp(a)
	})

	openSlow := func() {
		GinkgoHelper()
		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load([]db.SlowQuery{{QueryID: 7, Query: slowSQL, Database: "shop", User: "alice", Calls: 3}})
			a.switchView("slow")
			a.viewMap["slow"].Table().Select(1, 0)
		})
	}
	activeView := func() string {
		var s string
		onLoop(a, func() { s = a.activeView })
		return s
	}

	It("opens the explain page for a slow statement, with its database and source", func() {
		openSlow()
		Expect(pressOnLoop(a, 'e')).To(BeTrue())

		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() string { return explainPlanText(a) }).Should(ContainSubstring("Seq Scan on orders"))
		reqs := ex.requests()
		Expect(reqs).To(HaveLen(1))
		Expect(reqs[0].SQL).To(Equal(slowSQL))
		Expect(reqs[0].Database).To(Equal("shop"))
		Expect(reqs[0].Source).To(Equal(db.FromStatements))
	})

	It("opens from a query detail page, as pg_stat_activity text", func() {
		onLoop(a, func() {
			q := db.Query{ResourceBase: db.ResourceBase{PID: 5, State: "completed", Database: "shop"}, QueryText: "SELECT 1"}
			a.showDetail("query-detail", views.NewQueryDetailView(q, nil, a.display, nil, a.app, nil, nil, a.showDetail))
		})
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))
		reqs := ex.requests()
		Expect(reqs[0]).To(Equal(db.ExplainRequest{SQL: "SELECT 1", Database: "shop", Source: db.FromActivity}))
	})

	It("opens from a transaction detail page with its current statement", func() {
		onLoop(a, func() {
			t := db.Transaction{ResourceBase: db.ResourceBase{PID: 6, Database: "shop", State: "idle in transaction"}, QueryText: "DELETE FROM t", XactStart: time.Now()}
			d := views.NewTransactionDetailView(t, nil, a.display, nil, a.app, nil, nil, a.showDetail)
			a.showDetail("txn-detail", d)
			DeferCleanup(d.Stop)
		})
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))
		Expect(ex.requests()[0].SQL).To(Equal("DELETE FROM t"))
		Expect(ex.requests()[0].Source).To(Equal(db.FromActivity))
	})

	It("shows the plan with the statement above and the residual-risk footer", func() {
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(func() string { return explainPlanText(a) }).Should(ContainSubstring("Filter: (id = $1)"))
		var stmt, footer string
		onLoop(a, func() {
			d := a.pages.GetPage(explainPage).(*views.DetailView)
			stmt = d.GetItem(0).(*tview.TextView).GetText(true)
			footer = d.GetItem(2).(*tview.TextView).GetText(true)
		})
		Expect(stmt).To(ContainSubstring("SELECT"))
		Expect(footer).To(ContainSubstring("no ANALYZE"))
		Expect(footer).To(ContainSubstring("takes locks"))
		Expect(footer).To(ContainSubstring("Read-only profiles allow it"))
		Expect(footer).To(ContainSubstring("not visible in the statement"))
		Expect(footer).To(ContainSubstring("COPY ... TO PROGRAM"))
		Expect(footer).To(ContainSubstring("arbitrary code with tusk's privileges"))
		Expect(footer).NotTo(ContainSubstring("never"), "no wording that implies volatile code cannot run")
		Expect(footer).To(ContainSubstring("role tusk"))
		Expect(footer).To(ContainSubstring("search_path"))
	})

	It("shows a refusal inline, as an explanation", func() {
		ex.res, ex.err = nil, &db.ExplainRefusal{Reason: db.RefuseOtherDatabase, Message: `This statement ran in database "billing".`}
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(func() string { return explainPlanText(a) }).Should(And(ContainSubstring("Not explained"), ContainSubstring(`"billing"`)))
	})

	It("classifies a server error by SQLSTATE and never shows the server's message", func() {
		ex.res, ex.err = nil, &pgconn.PgError{Code: "55P03", Message: `could not obtain lock on relation "secret_t"`}
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(func() string { return explainPlanText(a) }).Should(ContainSubstring("timed out waiting for a lock"))
		Expect(explainPlanText(a)).To(ContainSubstring("SQLSTATE 55P03"))
		Expect(explainPlanText(a)).NotTo(ContainSubstring("secret_t"))
	})

	It("y copies the plan and Y the statement, plan and context", func() {
		clip := &fakeClipboard{}
		a.clip = clip
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(func() string { return explainPlanText(a) }).Should(ContainSubstring("Seq Scan"))

		pressOnLoop(a, 'y')
		Eventually(clip.copied).Should(Equal([]string{fakePlan}))
		Eventually(func() string { return status(a) }).Should(ContainSubstring("(plan)"))

		pressOnLoop(a, 'Y')
		Eventually(clip.copied).Should(HaveLen(2))
		rec := clip.copied()[1]
		Expect(rec).To(ContainSubstring("Database: shop"))
		Expect(rec).To(ContainSubstring("Role: tusk"))
		Expect(rec).To(ContainSubstring("Generic plan: true"))
		Expect(rec).To(ContainSubstring("Seq Scan on orders"))
	})

	It("says there is no plan to copy while it is still being made", func() {
		ex.gate = make(chan struct{})
		DeferCleanup(func() { close(ex.gate) })
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		pressOnLoop(a, 'y')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("not ready"))
	})

	It("Esc goes back and cancels a plan still being made", func() {
		ex.gate = make(chan struct{})
		ex.canceled = make(chan struct{})
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))

		onLoop(a, func() {
			Expect(a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))).To(BeNil())
		})
		Eventually(activeView).Should(Equal("slow"))
		Eventually(ex.canceled).Should(BeClosed())
	})

	It("leaves the key to screens with no statement", func() {
		onLoop(a, func() { a.switchView("databases") })
		onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil(), "not consumed") })
		Expect(ex.requests()).To(BeEmpty())
	})

	It("leaves the Rules view's e (edit) alone", func() {
		onLoop(a, func() { a.switchView("rules") })
		onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil(), "passed on to the rules view") })
		Expect(ex.requests()).To(BeEmpty())
	})

	It("flashes why when the selected row has no statement", func() {
		hidden := []db.SlowQuery{{QueryID: 9, Query: db.InsufficientPrivilegeText, Database: "shop"}}
		// The view fetches when it starts; have that return the same rows.
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return hidden, nil })
		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load(hidden)
			a.switchView("slow")
			a.viewMap["slow"].Table().Select(1, 0)
		})
		Expect(pressOnLoop(a, 'e')).To(BeTrue())
		Eventually(func() string { return status(a) }).Should(ContainSubstring("hides this statement's text"))
		Expect(activeView()).To(Equal("slow"))
		Expect(ex.requests()).To(BeEmpty())
	})

	It("flashes when nothing is selected", func() {
		sv := a.viewMap["slow"].(*views.SlowQueries)
		sv.SetFetch(func(context.Context) ([]db.SlowQuery, error) { return nil, nil })
		onLoop(a, func() {
			sv.Load(nil)
			a.switchView("slow")
		})
		pressOnLoop(a, 'e')
		Eventually(func() string { return status(a) }).Should(ContainSubstring("nothing selected"))
	})

	It("stays inert while a text input has focus", func() {
		openSlow()
		onLoop(a, func() { Expect(press(a, ':')).To(BeNil()) })
		onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil()) })
		Expect(ex.requests()).To(BeEmpty())
	})

	It("does nothing on the explain page itself", func() {
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))
		onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil()) })
		Expect(ex.requests()).To(HaveLen(1))
	})

	It("advertises e where it works, and in help", func() {
		onLoop(a, func() { a.switchView("queries") })
		Expect(status(a)).To(ContainSubstring("<e>explain"))
		onLoop(a, func() { a.switchView("databases") })
		Expect(status(a)).NotTo(ContainSubstring("<e>explain"))
		Expect(helpLines()).To(ContainElement(ContainSubstring("EXPLAIN")))
	})

	It("keeps the parent tab highlighted while on the explain page", func() {
		openSlow()
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		var parent string
		onLoop(a, func() { parent = a.parentView() })
		Expect(parent).To(Equal("slow"))
	})
})

var _ = Describe("explain confirmation for a privileged role", func() {
	var (
		a  *App
		ex *fakeExplainer
	)

	start := func(opts ...Option) {
		ex = &fakeExplainer{res: goodResult()}
		opts = append([]Option{WithExplainer(ex), WithClipboard(&fakeClipboard{})}, opts...)
		a = NewApp(testSession("test", ""), nil, opts...)
		rows := []db.SlowQuery{{QueryID: 7, Query: slowSQL, Database: "shop", User: "alice", Calls: 3}}
		a.viewMap["slow"].(*views.SlowQueries).SetFetch(func(context.Context) ([]db.SlowQuery, error) { return rows, nil })
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		runApp(a)
		onLoop(a, func() {
			a.viewMap["slow"].(*views.SlowQueries).Load(rows)
			a.switchView("slow")
			a.viewMap["slow"].Table().Select(1, 0)
		})
	}
	activeView := func() string {
		var s string
		onLoop(a, func() { s = a.activeView })
		return s
	}
	// modal finds the confirmation; pressButton presses a button of it. Button
	// 0 (Cancel) has focus when the modal opens, so it is pressed with Enter
	// alone; button 1 (Explain) needs the focus moved first.
	modal := func() *tview.Modal {
		var m *tview.Modal
		onLoop(a, func() { m, _ = a.pages.GetPage(explainConfirmPage).(*tview.Modal) })
		Expect(m).NotTo(BeNil(), "the confirmation is showing")
		return m
	}
	pressButton := func(m *tview.Modal, i int) {
		GinkgoHelper()
		onLoop(a, func() {
			if i > 0 {
				m.SetFocus(i)
			}
			m.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
		})
	}

	Context("when the role is privileged", func() {
		BeforeEach(func() {
			start()
			ex.privileged = true
		})

		It("asks first and plans nothing", func() {
			Expect(pressOnLoop(a, 'e')).To(BeTrue())
			Eventually(activeView).Should(Equal(explainConfirmPage))
			Consistently(ex.requests, 300*time.Millisecond).Should(BeEmpty())
		})

		It("defaults to Cancel: Enter alone goes back and plans nothing", func() {
			pressOnLoop(a, 'e')
			Eventually(activeView).Should(Equal(explainConfirmPage))
			pressButton(modal(), 0)
			Eventually(activeView).Should(Equal("slow"))
			Consistently(ex.requests, 300*time.Millisecond).Should(BeEmpty())
		})

		It("Esc cancels as well", func() {
			pressOnLoop(a, 'e')
			Eventually(activeView).Should(Equal(explainConfirmPage))
			onLoop(a, func() {
				Expect(a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))).To(BeNil())
			})
			Eventually(activeView).Should(Equal("slow"))
			Expect(ex.requests()).To(BeEmpty())
		})

		It("Explain plans, with the confirmation in the request", func() {
			pressOnLoop(a, 'e')
			Eventually(activeView).Should(Equal(explainConfirmPage))
			pressButton(modal(), 1)
			Eventually(activeView).Should(Equal(explainPage))
			Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))
			Expect(ex.requests()[0].ConfirmedRisk).To(BeTrue())
			Eventually(func() string { return explainPlanText(a) }).Should(ContainSubstring("Seq Scan"))
		})

		It("asks again on every press: a confirmation is not remembered", func() {
			pressOnLoop(a, 'e')
			Eventually(activeView).Should(Equal(explainConfirmPage))
			pressButton(modal(), 1)
			Eventually(activeView).Should(Equal(explainPage))
			Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))

			onLoop(a, func() {
				Expect(a.app.GetInputCapture()(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))).To(BeNil())
			})
			Eventually(activeView).Should(Equal("slow"))
			pressOnLoop(a, 'e')
			Eventually(activeView).Should(Equal(explainConfirmPage))
			Expect(ex.requests()).To(HaveLen(1), "nothing planned without a new confirmation")
			Eventually(func() int { return ex.probeCount() }).Should(Equal(2), "and the role is checked again")
		})

		It("states the risk plainly", func() {
			text := views.ExplainConfirmText(nil)
			Expect(text).To(ContainSubstring("arbitrary code"))
			Expect(text).To(ContainSubstring("superuser"))
			Expect(text).NotTo(ContainSubstring("could not check"))
		})
	})

	It("a role that is not privileged plans straight away, without a request to confirm", func() {
		start()
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainPage))
		Eventually(func() int { return len(ex.requests()) }).Should(Equal(1))
		Expect(ex.requests()[0].ConfirmedRisk).To(BeFalse())
		Expect(ex.probeCount()).To(Equal(1))
	})

	It("a role that cannot be checked is treated as privileged, and the modal says so", func() {
		start()
		ex.probeErr = errors.New("connection reset")
		pressOnLoop(a, 'e')
		Eventually(activeView).Should(Equal(explainConfirmPage))
		Expect(views.ExplainConfirmText(errors.New("x"))).To(ContainSubstring("could not check"))
		Expect(ex.requests()).To(BeEmpty())
	})

	It("drops the outcome if the person has moved on while the role was checked", func() {
		start()
		ex.privileged = true
		pressOnLoop(a, 'e')
		onLoop(a, func() { a.switchView("queries") })
		Consistently(activeView, 400*time.Millisecond).ShouldNot(Equal(explainConfirmPage))
	})

	Context("explain: off", func() {
		BeforeEach(func() { start(WithExplain(false)) })

		It("leaves e to the view, plans nothing and never probes", func() {
			onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil(), "not consumed") })
			Consistently(activeView, 300*time.Millisecond).Should(Equal("slow"))
			Expect(ex.requests()).To(BeEmpty())
			Expect(ex.probeCount()).To(BeZero())
		})

		It("hides the hint, on the lists", func() {
			onLoop(a, func() { a.switchView("queries") })
			Expect(status(a)).NotTo(ContainSubstring("<e>explain"))
		})

		It("keeps the Rules view's e (edit) working", func() {
			onLoop(a, func() { a.switchView("rules") })
			onLoop(a, func() { Expect(press(a, 'e')).NotTo(BeNil(), "passed on to the rules view") })
		})
	})

	It("follows the session: a profile with explain: off hides the key", func() {
		a = NewApp(testSessionWith(func(p *session.Parts) { p.ExplainOff = true }), nil,
			WithExplainer(&fakeExplainer{res: goodResult()}), WithClipboard(&fakeClipboard{}))
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		runApp(a)
		onLoop(a, func() { a.switchView("queries") })
		Expect(status(a)).NotTo(ContainSubstring("<e>explain"))
	})

	It("is on by default", func() {
		start()
		onLoop(a, func() { a.switchView("queries") })
		Expect(status(a)).To(ContainSubstring("<e>explain"))
	})
})

var _ = Describe("explain with no way to plan", func() {
	It("does not offer or use e", func() {
		a := NewApp(testSession("test", ""), nil)
		DeferCleanup(func() {
			for _, v := range a.viewMap {
				v.Stop()
			}
		})
		a.explainer = nil // a source that cannot plan
		a.updateStatus()
		Expect(statusText(a)).NotTo(ContainSubstring("<e>explain"))
		Expect(press(a, 'e')).NotTo(BeNil())
	})
})
