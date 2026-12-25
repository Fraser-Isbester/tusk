package views

import (
	"context"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/snapshot"
)

// webhookExec is an executor the TUI has never heard of: gated by the engine
// (it is not the log action) but neither cancel nor terminate.
type webhookExec struct {
	mu  sync.Mutex
	got []db.Target
}

func (w *webhookExec) Name() string { return "webhook" }
func (w *webhookExec) Execute(_ context.Context, _ db.Source, t db.Target) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, t)
	return nil
}
func (w *webhookExec) targets() []db.Target {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]db.Target(nil), w.got...)
}

type rolesDirectory struct{ roles []db.RoleAttr }

func (d rolesDirectory) RoleAttributes(context.Context) ([]db.RoleAttr, error) { return d.roles, nil }
func (d rolesDirectory) OwnBackend(int) bool                                   { return false }

var _ = Describe("firing a violation's action from the activity pane", func() {
	var (
		exec   *webhookExec
		engine *rules.Engine
		host   *fakeHost
		killer *Killer
		table  *tview.Table
		feed   *stubFeed
		app    *tview.Application
		q      db.Query
		msgs   []string
	)

	BeforeEach(func() {
		compiled, err := rules.BuildRules([]rules.RuleConfig{
			{Name: "hook", Resource: "query", When: "true", Action: "log", DryRun: true},
		}, false)
		Expect(err).NotTo(HaveOccurred())
		exec = &webhookExec{}
		compiled[0].Action = exec
		engine = rules.NewEngine(compiled, nil,
			rules.WithDirectory(rolesDirectory{roles: []db.RoleAttr{{Name: "alice"}}}))

		q = sampleQuery()
		// Dry-run: the tick records the violation and sends nothing, so what
		// runs below is the manual path alone.
		engine.Evaluate(context.Background(), rules.Snapshot{Queries: []db.Query{q}})
		Expect(exec.targets()).To(BeEmpty())

		host = newFakeHost()
		killer = NewKiller(&fakeSignaler{}, &fakeGuards{}, host, true)
		table = tview.NewTable()
		feed = &stubFeed{}
		feed.hub.Publish(snapshot.Snapshot{At: time.Now(), Queries: []db.Query{q}})
		app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
		msgs = nil
	})

	pressEnter := func() {
		items := renderActivityTable(table, q.ID(), feed, engine)
		for row, it := range items {
			if it.kind == actViolation {
				handleActivitySelect(row, items, q.ID(), table, nil, feed, app, engine, killer, nil,
					func(m string) { msgs = append(msgs, m) })
				return
			}
		}
		Fail("no violation row")
	}

	It("asks for confirmation before an unknown gated action runs", func() {
		pressEnter()
		Expect(host.opened).To(Equal(1), "a confirmation is shown")
		Expect(exec.targets()).To(BeEmpty(), "nothing runs before the answer")

		host.press(char('n'))
		Consistently(exec.targets).Should(BeEmpty())
	})

	It("runs it once, on the target shown, after confirmation", func() {
		v := engine.RecentViolations()[0]
		pressEnter()
		Expect(host.opened).To(Equal(1))
		host.press(char('y'))
		host.drain()

		Expect(exec.targets()).To(HaveLen(1))
		Expect(exec.targets()[0].Key()).To(Equal(v.Target.Key()))
		Expect(msgs).To(ConsistOf(ContainSubstring("executed webhook")))
	})
})
