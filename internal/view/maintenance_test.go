package view

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
	"github.com/fraser-isbester/tusk/internal/watch/watchtest"
)

const freezeMax = int64(200_000_000)

func tmaint(name string, live, dead, xidAge int64) client.TableMaintenance {
	return client.TableMaintenance{Schema: "public", Name: name, Live: live, Dead: dead, XIDAge: xidAge, FreezeMaxAge: freezeMax}
}

func vacuumJob(pid int, table string, done, total int64) client.MaintenanceJob {
	return client.MaintenanceJob{
		Kind: "vacuum", PID: pid, User: "alice", Database: "app", Table: table, Phase: "scanning heap",
		BlocksDone: i64(done), BlocksTotal: i64(total), IndexPasses: 1, Duration: dur(95 * time.Second),
	}
}

var _ = Describe("maintenance thresholds and formatting", func() {
	DescribeTable("xidLevel flags 50% and 80% of the freeze limit or of wraparound",
		func(freeze, wrap float64, want render.Level) { Expect(render.XIDLevel(freeze, wrap)).To(Equal(want)) },
		Entry("young", 5.0, 0.2, render.LevelOK),
		Entry("just under half", 49.9, 1.0, render.LevelOK),
		Entry("half of the freeze limit", 50.0, 1.0, render.LevelWarn),
		Entry("under 80", 79.9, 1.0, render.LevelWarn),
		Entry("80% of the freeze limit", 80.0, 1.0, render.LevelCrit),
		Entry("past the freeze limit", 140.0, 6.0, render.LevelCrit),
		Entry("wraparound alone can raise it", 10.0, 55.0, render.LevelWarn),
		Entry("and lower nothing", 10.0, 85.0, render.LevelCrit),
	)

	DescribeTable("deadLevel ignores small tables and rates the dead share",
		func(t client.TableMaintenance, want render.Level) { Expect(render.DeadLevel(t)).To(Equal(want)) },
		Entry("a few dead tuples, all of the table", tmaint("t", 0, 999, 0), render.LevelOK),
		Entry("plenty, a small share", tmaint("t", 100_000, 5_000, 0), render.LevelOK),
		Entry("a fifth", tmaint("t", 8_000, 2_000, 0), render.LevelWarn),
		Entry("half", tmaint("t", 5_000, 5_000, 0), render.LevelCrit),
		Entry("clean", tmaint("t", 5_000, 0, 0), render.LevelOK),
	)

	It("rates a table by the worse of its XID age and dead tuples", func() {
		Expect(render.TableLevel(tmaint("t", 100, 0, 10))).To(Equal(render.LevelOK))
		Expect(render.TableLevel(tmaint("t", 100, 0, 100_000_000))).To(Equal(render.LevelWarn), "50% of the freeze limit")
		Expect(render.TableLevel(tmaint("t", 100, 0, 170_000_000))).To(Equal(render.LevelCrit))
		Expect(render.TableLevel(tmaint("t", 8_000, 2_000, 10))).To(Equal(render.LevelWarn), "dead tuples alone")
		Expect(render.TableLevel(tmaint("t", 5_000, 5_000, 100_000_000))).To(Equal(render.LevelCrit), "the worse of the two")
		t := tmaint("t", 100, 0, 100_000_000)
		t.FreezeMaxAge = 1_000_000_000
		Expect(render.TableLevel(t)).To(Equal(render.LevelOK), "a table's own freeze limit is used")
	})

	It("rates a database by its age", func() {
		Expect(render.DatabaseLevel(client.DatabaseAge{XIDAge: 10}, freezeMax)).To(Equal(render.LevelOK))
		Expect(render.DatabaseLevel(client.DatabaseAge{XIDAge: 120_000_000}, freezeMax)).To(Equal(render.LevelWarn))
		Expect(render.DatabaseLevel(client.DatabaseAge{XIDAge: 190_000_000}, freezeMax)).To(Equal(render.LevelCrit))
	})

	It("rates an xmin holder by its XID age and how long it has been open", func() {
		now := time.Now()
		ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
		Expect(render.HolderLevel(client.XminHolder{Age: 10, Since: ago(time.Minute)}, freezeMax, now)).To(Equal(render.LevelOK))
		Expect(render.HolderLevel(client.XminHolder{Age: 10, Since: ago(2 * time.Hour)}, freezeMax, now)).To(Equal(render.LevelWarn))
		Expect(render.HolderLevel(client.XminHolder{Age: 10, Since: ago(48 * time.Hour)}, freezeMax, now)).To(Equal(render.LevelCrit))
		Expect(render.HolderLevel(client.XminHolder{Age: 150_000_000}, freezeMax, now)).To(Equal(render.LevelWarn), "no open time, old by XIDs")
		Expect(render.HolderLevel(client.XminHolder{Age: 10}, freezeMax, now)).To(Equal(render.LevelOK))
	})

	It("flags an autovacuum to prevent wraparound, not a hidden job", func() {
		Expect(render.JobLevel(client.MaintenanceJob{Kind: "vacuum", Autovacuum: true})).To(Equal(render.LevelOK))
		Expect(render.JobLevel(client.MaintenanceJob{Kind: "vacuum", Autovacuum: true, Wraparound: true})).To(Equal(render.LevelCrit))
		Expect(render.JobLevel(client.MaintenanceJob{Hidden: true, Wraparound: true})).To(Equal(render.LevelOK))
	})

	DescribeTable("jobLabel",
		func(j client.MaintenanceJob, want string) { Expect(render.JobLabel(j)).To(Equal(want)) },
		Entry("manual vacuum", client.MaintenanceJob{Kind: "vacuum"}, "vacuum"),
		Entry("autovacuum", client.MaintenanceJob{Kind: "vacuum", Autovacuum: true}, "autovacuum"),
		Entry("to prevent wraparound", client.MaintenanceJob{Kind: "vacuum", Autovacuum: true, Wraparound: true}, "autovacuum (wraparound)"),
		Entry("analyze", client.MaintenanceJob{Kind: "analyze"}, "analyze"),
		Entry("autoanalyze", client.MaintenanceJob{Kind: "analyze", Autovacuum: true}, "autoanalyze"),
		Entry("create index", client.MaintenanceJob{Kind: "create index", Command: "CREATE INDEX CONCURRENTLY"}, "create index concurrently"),
		Entry("vacuum full is reported by the cluster view", client.MaintenanceJob{Kind: "cluster", Command: "VACUUM FULL"}, "vacuum full"),
		Entry("no command", client.MaintenanceJob{Kind: "cluster"}, "cluster"),
	)

	DescribeTable("formatCount",
		func(n int64, want string) { Expect(render.FormatCount(n)).To(Equal(want)) },
		Entry("small", int64(950), "950"),
		Entry("thousands", int64(1_200), "1.2K"),
		Entry("millions", int64(3_400_000), "3.4M"),
		Entry("billions", int64(2_147_483_647), "2.1B"),
		Entry("zero", int64(0), "0"),
	)

	DescribeTable("progress",
		func(j client.MaintenanceJob, want string) { Expect(render.JobProgress(j)).To(Equal(want)) },
		Entry("half", vacuumJob(1, "t", 345, 690), "█████░░░░░  50.0%  345/690 blk"),
		Entry("done", vacuumJob(1, "t", 690, 690), "██████████ 100.0%  690/690 blk"),
		Entry("hidden", client.MaintenanceJob{Hidden: true}, "-"),
		Entry("a phase with no block counts", client.MaintenanceJob{BlocksDone: i64(0), BlocksTotal: i64(0)}, "-"),
	)

	It("words the last vacuum and marks an automatic one", func() {
		now := time.Now()
		h := func(n int) *time.Time { t := now.Add(-time.Duration(n) * time.Hour); return &t }
		Expect(render.LastTime(nil, nil, now)).To(Equal("never"))
		Expect(render.LastTime(h(3), nil, now)).To(Equal("3h ago"))
		Expect(render.LastTime(nil, h(50), now)).To(Equal("2d ago (auto)"))
		Expect(render.LastTime(h(1), h(5), now)).To(Equal("1h ago"), "the later of the two")
		Expect(render.LastTime(h(5), h(1), now)).To(Equal("1h ago (auto)"))
	})
})

var _ = Describe("maintenance view", func() {
	var (
		mu     sync.Mutex
		status *client.MaintenanceStatus
		err    error
		rec    *recorder
		v      *Maintenance
	)
	set := func(f func()) { mu.Lock(); defer mu.Unlock(); f() }
	cycle := func() { v.refresh(); v.render() }
	text := func() string {
		out := make([]string, 0, len(v.stack.shown))
		for _, p := range v.stack.shown {
			out = append(out, p.text())
		}
		return strings.Join(out, "\n")
	}

	full := func() *client.MaintenanceStatus {
		now := time.Now()
		old := now.Add(-3 * time.Hour)
		return &client.MaintenanceStatus{
			Database: "app", FreezeMaxAge: freezeMax, SeesAll: true,
			Jobs: []client.MaintenanceJob{
				vacuumJob(100, "orders", 345, 690),
				{Kind: "vacuum", PID: 101, Database: "app", Table: "events", Phase: "scanning heap", Autovacuum: true, Wraparound: true,
					BlocksDone: i64(10), BlocksTotal: i64(100), Duration: dur(time.Hour)},
			},
			Databases: []client.DatabaseAge{{Name: "app", XIDAge: 120_000_000}, {Name: "postgres", XIDAge: 1_000_000}},
			Holders: []client.XminHolder{
				{Kind: client.HolderSession, ID: "4242", PID: 4242, User: "bob", Detail: "psql app idle in transaction", Query: "SELECT *\n  FROM orders", Age: 5_000_000, Since: &old},
				{Kind: client.HolderSlot, ID: "stuck_slot", Detail: "physical", Age: 40_000},
			},
			Tables: []client.TableMaintenance{
				tmaint("orders", 1_000_000, 10, 190_000_000),
				tmaint("events", 5_000, 5_000, 120_000_000),
				tmaint("users", 100, 0, 5_000),
				{Schema: "public", Name: "never_vacuumed", Live: 3, Dead: 0, XIDAge: 10, FreezeMaxAge: freezeMax},
			},
		}
	}

	BeforeEach(func() {
		rec = &recorder{}
		set(func() { status, err = full(), nil })
		v = NewMaintenanceView(&clienttest.Fake{}, nil)
		v.SetHealth(rec)
		v.SetFetch(func(context.Context) (*client.MaintenanceStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			return status, err
		})
	})

	Describe("rendering", func() {
		BeforeEach(cycle)

		It("shows running jobs with a progress bar, duration and owner", func() {
			Expect(text()).To(And(
				ContainSubstring("RUNNING MAINTENANCE (2)"),
				ContainSubstring("vacuum | 100 | app.orders | scanning heap | █████░░░░░  50.0%  345/690 blk | 1 | 1m35s | alice"),
			))
		})

		It("marks an autovacuum to prevent wraparound in red", func() {
			row := rowWith(v.jobs.t, "autovacuum (wraparound)")
			Expect(row).To(BeNumerically(">", 0))
			Expect(rowColor(v.jobs.t, row)).To(Equal(theme.ColorRed))
			Expect(rowColor(v.jobs.t, rowWith(v.jobs.t, "vacuum"))).To(Equal(theme.ColorFg))
		})

		It("shows every database's XID age against both limits, the connected one marked", func() {
			Expect(text()).To(And(
				ContainSubstring("DATABASE XID AGE"),
				ContainSubstring("app (connected) | 120.0M | 60.0% | 5.6%"),
				ContainSubstring("postgres | 1.0M | 0.5% | 0.0%"),
			))
			Expect(rowColor(v.databases.t, rowWith(v.databases.t, "app (connected)"))).To(Equal(theme.ColorYellow), "60% of the freeze limit")
			Expect(rowColor(v.databases.t, rowWith(v.databases.t, "postgres"))).To(Equal(theme.ColorFg))
		})

		It("shows the oldest xmin holder first, with how to clear it", func() {
			Expect(text()).To(And(
				ContainSubstring("OLDEST XMIN HOLDERS"),
				ContainSubstring("session | pid 4242 | 5.0M | 3h0m | bob | psql app idle in transaction | SELECT * FROM orders"),
				ContainSubstring("slot xmin | stuck_slot | 40.0K"),
				ContainSubstring("end that transaction, drop the slot, or roll back the prepared transaction"),
			))
			Expect(v.holders.keys[1]).To(Equal("holder/session/4242"))
			Expect(rowColor(v.holders.t, rowWith(v.holders.t, "session"))).To(Equal(theme.ColorYellow), "open for hours")
		})

		It("lists tables with dead tuples, vacuum and analyze times, XID age and both percentages", func() {
			Expect(text()).To(And(
				ContainSubstring("TABLES IN app"),
				ContainSubstring("public.orders | 10 | 0.0% | 1.0M | never | never | 190.0M | 95.0% | 8.8%"),
				ContainSubstring("public.events | 5.0K | 50.0% | 5.0K | never | never | 120.0M | 60.0% | 5.6%"),
				ContainSubstring("not a bloat estimate"),
			))
		})

		It("highlights tables near the freeze limit or full of dead tuples", func() {
			Expect(rowColor(v.tables.t, rowWith(v.tables.t, "public.orders"))).To(Equal(theme.ColorRed), "95% of the freeze limit")
			Expect(rowColor(v.tables.t, rowWith(v.tables.t, "public.events"))).To(Equal(theme.ColorRed), "half dead")
			Expect(rowColor(v.tables.t, rowWith(v.tables.t, "public.users"))).To(Equal(theme.ColorFg))
		})

		It("keeps the server's order: oldest XID age first", func() {
			Expect(v.tables.keys[1:]).To(Equal([]string{
				"table/public.orders", "table/public.events", "table/public.users", "table/public.never_vacuumed",
			}))
		})

		It("lays out all four panes, the tables with the cursor", func() {
			Expect(v.stack.shown).To(Equal([]*pane{v.jobs, v.databases, v.holders, v.tables}))
			Expect(v.Table()).To(BeIdenticalTo(v.tables.t))
			Expect(v.Primitive()).To(BeIdenticalTo(v.stack.root))
		})

		It("counts running jobs and tables", func() {
			Expect(v.ItemCount()).To(Equal(6))
		})

		It("reports a refresh to the health reporter", func() {
			n, got := rec.latest("maintenance")
			Expect(n).To(Equal(1))
			Expect(got).NotTo(HaveOccurred())
		})

		It("says nothing is running, and nothing holds vacuum back, when that is so", func() {
			set(func() { status.Jobs, status.Holders = nil, nil })
			cycle()
			Expect(text()).To(And(
				ContainSubstring("No vacuum, analyze, create index or cluster is running."),
				ContainSubstring("Nothing holds back vacuum"),
			))
			Expect(v.jobs.items()).To(BeZero())
		})

		It("says so when the database has no tables", func() {
			set(func() { status.Tables = nil })
			cycle()
			Expect(text()).To(ContainSubstring("No tables in app."))
		})

		It("shows a job it may not see as hidden, not zero, with the privilege hint", func() {
			set(func() {
				status.SeesAll = false
				status.Jobs = []client.MaintenanceJob{{Kind: "vacuum", PID: 7, Database: "app", Hidden: true, Duration: dur(time.Minute)}}
			})
			cycle()
			Expect(text()).To(And(ContainSubstring("vacuum | 7 | app | hidden | - | - | 1m0s"), ContainSubstring("pg_monitor")))
			Expect(rowColor(v.jobs.t, rowWith(v.jobs.t, "vacuum"))).To(Equal(render.ColorMuted))
		})

		It("warns that jobs and holders may be missing when the role cannot see other sessions", func() {
			set(func() { status.SeesAll = false })
			cycle()
			Expect(text()).To(ContainSubstring("may be missing"))
		})

		It("caps long lists and counts the rest", func() {
			set(func() {
				status.Jobs = nil
				for i := range 9 {
					status.Jobs = append(status.Jobs, vacuumJob(200+i, "t", 1, 2))
				}
				status.Databases = nil
				for i := range 8 {
					status.Databases = append(status.Databases, client.DatabaseAge{Name: "d" + string(rune('a'+i)), XIDAge: int64(100 - i)})
				}
			})
			cycle()
			Expect(text()).To(And(ContainSubstring("3 more running"), ContainSubstring("3 more databases")))
			Expect(v.jobs.items()).To(Equal(maxJobRows))
			Expect(v.databases.items()).To(Equal(maxDatabaseRows))
		})

		It("escapes brackets in table names", func() {
			set(func() {
				status.Tables = []client.TableMaintenance{{Schema: "[red]s", Name: "t", FreezeMaxAge: freezeMax}}
			})
			cycle()
			Expect(v.tables.t.GetCell(1, 0).Text).To(Equal(render.EscapeTags("[red]s.t")))
		})
	})

	Describe("failures", func() {
		It("shows the error, not empty panes, when the first load fails", func() {
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(text()).To(ContainSubstring("Cannot load"))
			Expect(v.stack.shown).To(Equal([]*pane{v.tables}))
			Expect(v.ItemCount()).To(BeZero())
			_, got := rec.latest("maintenance")
			Expect(got).To(MatchError(io.ErrUnexpectedEOF))
		})

		It("shows nothing before the first fetch", func() {
			v.render()
			Expect(text()).NotTo(ContainSubstring("No tables"))
			Expect(text()).NotTo(ContainSubstring("Cannot load"))
		})

		It("keeps the last good rows, marks every pane stale and recovers", func() {
			cycle()
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(text()).To(ContainSubstring("public.orders"))
			for _, p := range []*pane{v.jobs, v.databases, v.holders, v.tables} {
				Expect(p.t.GetTitle()).To(And(ContainSubstring("STALE"), ContainSubstring("connection lost")))
				Expect(p.t.GetBorderColor()).To(Equal(theme.ColorRed))
			}

			set(func() { err = nil; status.Tables = status.Tables[:1] })
			cycle()
			Expect(v.tables.items()).To(Equal(1))
			Expect(v.tables.t.GetTitle()).NotTo(ContainSubstring("STALE"))
			Expect(v.tables.t.GetBorderColor()).NotTo(Equal(theme.ColorRed))
		})

		It("is not an empty state when an outage follows an empty database", func() {
			set(func() { status.Tables = nil })
			cycle()
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(v.tables.t.GetTitle()).To(ContainSubstring("STALE"))
		})
	})

	Describe("selection", func() {
		BeforeEach(cycle)
		focus := func(p *pane, text string) {
			GinkgoHelper()
			row := rowWith(p.t, text)
			Expect(row).To(BeNumerically(">", 0), text)
			v.stack.cur = p
			p.t.Select(row, 0)
		}

		It("starts on a table row", func() {
			Expect(v.selectedKey()).To(Equal("table/public.orders"))
		})

		It("follows the table, not the row number, when the order changes", func() {
			focus(v.tables, "public.users")
			Expect(v.selectedKey()).To(Equal("table/public.users"))
			set(func() {
				status.Tables = append([]client.TableMaintenance{tmaint("aged", 1, 0, 199_000_000)}, status.Tables...)
			})
			cycle()
			Expect(v.selectedKey()).To(Equal("table/public.users"))
		})

		It("keeps the row through failure and recovery", func() {
			focus(v.tables, "public.events")
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(v.selectedKey()).To(Equal("table/public.events"))
			set(func() { err = nil })
			cycle()
			Expect(v.selectedKey()).To(Equal("table/public.events"))
		})

		It("follows a holder when an older one appears above it", func() {
			focus(v.holders, "slot xmin")
			set(func() {
				status.Holders = append([]client.XminHolder{{Kind: client.HolderPrepared, ID: "gid1", Age: 9_000_000}}, status.Holders...)
			})
			cycle()
			Expect(v.selectedKey()).To(Equal("holder/slot xmin/stuck_slot"))
		})

		It("moves to the nearest row when the selected one is gone", func() {
			focus(v.tables, "public.users")
			set(func() { status.Tables = status.Tables[:2] })
			cycle()
			Expect(v.selectedKey()).To(Equal("table/public.events"))
		})
	})

	Describe("panes and Enter", func() {
		BeforeEach(cycle)

		It("cycles the cursor through the panes with Tab", func() {
			tab := func(p *pane, k tcell.Key) {
				Expect(p.t.GetInputCapture()(tcell.NewEventKey(k, 0, tcell.ModNone))).To(BeNil())
			}
			tab(v.tables, tcell.KeyTab)
			Expect(v.Table()).To(BeIdenticalTo(v.jobs.t), "wraps from the last pane to the first")
			tab(v.jobs, tcell.KeyTab)
			Expect(v.Table()).To(BeIdenticalTo(v.databases.t))
			tab(v.databases, tcell.KeyBacktab)
			Expect(v.Table()).To(BeIdenticalTo(v.jobs.t))
		})

		It("opens the table under the cursor on Enter, and only from the tables pane", func() {
			var opened []string
			v.OnSelectTable(func(schema, name string) { opened = append(opened, schema+"."+name) })
			v.tables.t.Select(rowWith(v.tables.t, "public.events"), 0)

			enter := func(p *pane) {
				p.t.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
			}
			enter(v.tables)
			Expect(opened).To(Equal([]string{"public.events"}))

			v.stack.cycle(1) // to the jobs pane
			t, ok := v.SelectedTable()
			Expect(ok).To(BeFalse(), "the cursor is not in the tables pane")
			Expect(t).To(Equal(client.TableMaintenance{}))
			enter(v.jobs)
			Expect(opened).To(HaveLen(1), "a job row opens nothing")
		})

		It("does not open the explanation row of an empty table list", func() {
			set(func() { status.Tables = nil })
			cycle()
			_, ok := v.SelectedTable()
			Expect(ok).To(BeFalse())
		})
	})

	Describe("filtering", func() {
		BeforeEach(cycle)

		It("filters every pane at once", func() {
			v.SetFilter("orders")
			Expect(v.tables.keys[1:]).To(Equal([]string{"table/public.orders"}))
			Expect(v.jobs.keys[1:]).To(Equal([]string{"job/100"}))
			Expect(v.holders.keys[1:]).To(Equal([]string{"holder/session/4242"}), "the query mentions the table")
			Expect(text()).NotTo(ContainSubstring("public.events"))
		})

		It("says which pane has no match", func() {
			v.SetFilter("events")
			Expect(text()).To(And(ContainSubstring("No holder matches the filter"), ContainSubstring("No database matches the filter")))
			Expect(v.tables.keys[1:]).To(Equal([]string{"table/public.events"}))
		})

		It("tells a filter that matches nothing from an empty database", func() {
			v.SetFilter("zzz")
			Expect(text()).To(And(ContainSubstring("No table matches the filter"), ContainSubstring("No running job matches the filter")))
			Expect(text()).NotTo(ContainSubstring("No tables in app"))
		})
	})

	Describe("refresh loop", func() {
		var (
			r       *watch.Refresher
			timers  *watchtest.Timers
			app     *tview.Application
			fetched chan struct{}
		)
		const wait = 2 * time.Second

		BeforeEach(func() {
			r, timers = watchtest.New(2 * time.Second)
			v = NewMaintenanceView(&clienttest.Fake{}, r)
			fetched = make(chan struct{}, 16)
			v.SetFetch(func(context.Context) (*client.MaintenanceStatus, error) {
				fetched <- struct{}{}
				return &client.MaintenanceStatus{Database: "app"}, nil
			})
			app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
			app.SetRoot(v.Primitive(), true)
			appDone := make(chan struct{})
			go func() { defer close(appDone); _ = app.Run() }()
			DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone })

			v.Start(app)
			Eventually(fetched).WithTimeout(wait).Should(Receive(), "initial load")
		})

		It("polls every 10s, never faster than the shared interval", func() {
			Expect(timers.Count()).To(Equal(1))
			Expect(timers.Period(0)).To(Equal(10 * time.Second))
		})

		It("does not refetch while paused, and refetches on resume", func() {
			r.SetPaused(true)
			timers.FirePaused(0)
			Expect(fetched).NotTo(Receive())
			r.SetPaused(false)
			Eventually(fetched).WithTimeout(wait).Should(Receive())
		})

		It("a second Start replaces the first loop and Stop is idempotent", func() {
			v.Start(app)
			Eventually(fetched).WithTimeout(wait).Should(Receive())
			r.Refresh()
			Eventually(fetched).WithTimeout(wait).Should(Receive())
			Expect(fetched).NotTo(Receive())
			v.Stop()
			v.Stop()
		})
	})
})
