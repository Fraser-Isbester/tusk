package demo_test

import (
	"context"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/demo"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// frame is everything the simulation can be asked, at one moment.
type frame struct {
	Now          time.Time
	Queries      []client.Query
	Transactions []client.Transaction
	Locks        []client.Lock
	Info         *client.ServerInfo
	Stats        *client.DatabaseStats
	Conns        []client.ConnectionGroup
	Tables       []client.TableInfo
	Indexes      []client.IndexInfo
	Slow         []client.SlowQuery
	Repl         *client.ReplicationStatus
	Maint        *client.MaintenanceStatus
}

func capture(s *demo.Sim) frame {
	GinkgoHelper()
	ctx := context.Background()
	var f frame
	var err error
	f.Now = s.Now()
	f.Queries, err = s.GetActiveQueries(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Transactions, err = s.GetTransactions(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Locks, err = s.GetLocks(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Info, err = s.GetServerInfo(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Stats, err = s.GetDatabaseStats(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Conns, err = s.GetConnections(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Tables, err = s.GetTables(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Indexes, err = s.GetIndexes(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Slow, err = s.GetSlowQueries(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Repl, err = s.GetReplication(ctx)
	Expect(err).NotTo(HaveOccurred())
	f.Maint, err = s.GetMaintenance(ctx)
	Expect(err).NotTo(HaveOccurred())
	return f
}

func run(seed int64, steps int) []frame {
	s := demo.New(seed)
	frames := []frame{capture(s)}
	for i := 0; i < steps; i++ {
		s.Step(time.Second)
		frames = append(frames, capture(s))
	}
	return frames
}

func pids[T any](xs []T, pid func(T) int) []int {
	out := make([]int, 0, len(xs))
	for _, x := range xs {
		out = append(out, pid(x))
	}
	return out
}

var _ = Describe("the simulation", func() {
	Describe("determinism", func() {
		It("gives identical snapshots for the same seed over many ticks", func() {
			a, b := run(7, 120), run(7, 120)
			Expect(a).To(Equal(b))
		})

		It("differs for another seed", func() {
			Expect(run(1, 30)).NotTo(Equal(run(2, 30)))
		})

		It("is not changed by being looked at", func() {
			quiet := demo.New(3)
			for i := 0; i < 20; i++ {
				quiet.Step(time.Second)
			}
			watched := demo.New(3)
			for i := 0; i < 20; i++ {
				for j := 0; j < 3; j++ {
					capture(watched)
				}
				watched.Step(time.Second)
			}
			Expect(capture(watched)).To(Equal(capture(quiet)))
		})

		It("keeps its own clock: the virtual time is the base plus one second per step", func() {
			s := demo.New(1)
			before := s.Now()
			ticks := s.Ticks()
			s.Step(5 * time.Second)
			Expect(s.Now().Sub(before)).To(Equal(5 * time.Second))
			Expect(s.Ticks()).To(Equal(ticks + 1))
			Expect(s.Now().Year()).To(Equal(2026))
		})

		It("only shifts timestamps when anchored elsewhere", func() {
			ctx := context.Background()
			base := time.Date(2030, 3, 4, 5, 6, 7, 0, time.UTC)
			a, b := demo.New(3), demo.NewAt(3, base)
			for i := 0; i < 20; i++ {
				a.Step(time.Second)
				b.Step(time.Second)
			}
			offset := b.Now().Sub(a.Now())
			qa, _ := a.GetActiveQueries(ctx)
			qb, _ := b.GetActiveQueries(ctx)
			Expect(qb).To(HaveLen(len(qa)))
			for i := range qa {
				Expect(qb[i].PID).To(Equal(qa[i].PID))
				Expect(qb[i].BackendStart.Sub(qa[i].BackendStart)).To(Equal(offset))
			}
		})
	})

	Describe("the scenario", func() {
		var s *demo.Sim
		ctx := context.Background()

		BeforeEach(func() { s = demo.New(1) })

		It("starts with an idle-in-transaction holder and a blocking chain behind it", func() {
			txns, _ := s.GetTransactions(ctx)
			var holder *client.Transaction
			for i := range txns {
				if txns[i].PID == demo.PIDHolder {
					holder = &txns[i]
				}
			}
			Expect(holder).NotTo(BeNil())
			Expect(holder.State).To(Equal("idle in transaction"))
			Expect(holder.XactDuration).To(BeNumerically(">=", 10*time.Second))

			locks, _ := s.GetLocks(ctx)
			type pair struct{ blocked, blocking int }
			got := make([]pair, 0, len(locks))
			for _, l := range locks {
				got = append(got, pair{l.BlockedPID, l.BlockingPID})
			}
			Expect(got).To(ConsistOf(
				pair{demo.PIDWaiter1, demo.PIDHolder},
				pair{demo.PIDWaiter2, demo.PIDWaiter1},
				pair{demo.PIDWaiter3, demo.PIDHolder},
			))
		})

		It("has a slow query, a running vacuum and two standbys", func() {
			qs, _ := s.GetActiveQueries(ctx)
			var slow *client.Query
			for i := range qs {
				if qs[i].PID == demo.PIDSlow {
					slow = &qs[i]
				}
			}
			Expect(slow).NotTo(BeNil())
			Expect(slow.State).To(Equal("active"))

			m, _ := s.GetMaintenance(ctx)
			Expect(m.Jobs).To(HaveLen(1))
			Expect(m.Jobs[0].Kind).To(Equal("VACUUM"))
			pct, ok := m.Jobs[0].Percent()
			Expect(ok).To(BeTrue())
			Expect(pct).To(BeNumerically(">", 0))

			r, _ := s.GetReplication(ctx)
			Expect(r.Replicas).To(HaveLen(2))
			Expect(r.Slots).NotTo(BeEmpty())
		})

		It("lets replication lag wobble instead of holding still", func() {
			seen := map[int64]bool{}
			for i := 0; i < 40; i++ {
				s.Step(time.Second)
				r, _ := s.GetReplication(ctx)
				seen[*r.Replicas[0].ReplayLagBytes] = true
			}
			Expect(len(seen)).To(BeNumerically(">", 20))
		})

		It("makes the vacuum progress and finish", func() {
			first, _ := s.GetMaintenance(ctx)
			p0, _ := first.Jobs[0].Percent()
			for i := 0; i < 10; i++ {
				s.Step(time.Second)
			}
			later, _ := s.GetMaintenance(ctx)
			p1, _ := later.Jobs[0].Percent()
			Expect(p1).To(BeNumerically(">", p0))
			for i := 0; i < 60; i++ {
				s.Step(time.Second)
			}
			done, _ := s.GetMaintenance(ctx)
			for _, j := range done.Jobs {
				Expect(j.Table).NotTo(Equal("public.orders"), "the orders vacuum finished")
			}
		})

		Describe("terminate", func() {
			It("makes the backend disappear and releases the chain, one link at a time", func() {
				Expect(s.TerminateBackendByID(ctx, client.BackendTarget(client.BackendID{PID: demo.PIDHolder}))).To(Succeed())
				qs, _ := s.GetActiveQueries(ctx)
				Expect(pids(qs, func(q client.Query) int { return q.PID })).NotTo(ContainElement(demo.PIDHolder))

				s.Step(time.Second)
				locks, _ := s.GetLocks(ctx)
				blocked := make([]int, 0, len(locks))
				for _, l := range locks {
					blocked = append(blocked, l.BlockedPID)
				}
				Expect(blocked).To(ConsistOf(demo.PIDWaiter2), "only the session behind waiter 1 still waits")

				for i := 0; i < 6; i++ {
					s.Step(time.Second)
				}
				locks, _ = s.GetLocks(ctx)
				Expect(locks).To(BeEmpty())
				Expect(s.Terminated()).To(Equal(1))
			})

			It("keeps a terminated scripted backend gone", func() {
				Expect(s.TerminateBackendByID(ctx, client.BackendTarget(client.BackendID{PID: demo.PIDHolder}))).To(Succeed())
				for i := 0; i < 90; i++ {
					s.Step(time.Second)
				}
				txns, _ := s.GetTransactions(ctx)
				Expect(pids(txns, func(t client.Transaction) int { return t.PID })).NotTo(ContainElement(demo.PIDHolder))
			})

			It("replaces a terminated worker with a new connection", func() {
				before, _ := s.GetActiveQueries(ctx)
				var worker int
				for _, q := range before {
					if q.PID >= 5000 {
						worker = q.PID
						break
					}
				}
				Expect(worker).NotTo(BeZero())
				Expect(s.TerminateBackendByID(ctx, client.BackendTarget(client.BackendID{PID: worker}))).To(Succeed())
				s.Step(time.Second)
				after, _ := s.GetActiveQueries(ctx)
				Expect(pids(after, func(q client.Query) int { return q.PID })).NotTo(ContainElement(worker))
				Expect(len(after)).To(BeNumerically(">=", len(before)-1))
			})

			It("ignores a backend that is not there", func() {
				Expect(s.TerminateBackendByID(ctx, client.BackendTarget(client.BackendID{PID: 999999}))).To(Succeed())
				Expect(s.Terminated()).To(BeZero())
			})
		})

		Describe("cancel", func() {
			It("ends the slow query but leaves the backend", func() {
				Expect(s.CancelQueryByID(ctx, client.BackendTarget(client.BackendID{PID: demo.PIDSlow}))).To(Succeed())
				qs, _ := s.GetActiveQueries(ctx)
				for _, q := range qs {
					if q.PID == demo.PIDSlow {
						Expect(q.State).To(Equal("idle"))
					}
				}
				Expect(s.Canceled()).To(Equal(1))
			})

			It("has nothing to cancel on an idle-in-transaction session", func() {
				Expect(s.CancelQueryByID(ctx, client.BackendTarget(client.BackendID{PID: demo.PIDHolder}))).To(Succeed())
				txns, _ := s.GetTransactions(ctx)
				Expect(pids(txns, func(t client.Transaction) int { return t.PID })).To(ContainElement(demo.PIDHolder))
				Expect(s.Canceled()).To(BeZero())
			})
		})
	})

	Describe("rules", func() {
		It("compile, and are all dry runs", func() {
			built, err := rules.BuildRules(demo.Rules(), false)
			Expect(err).NotTo(HaveOccurred())
			Expect(built).NotTo(BeEmpty())
			for _, r := range built {
				Expect(r.DryRun).To(BeTrue(), r.Name)
			}
		})

		It("record violations as the scenario unfolds, without touching anything", func() {
			s := demo.New(1)
			built, err := rules.BuildRules(demo.Rules(), false)
			Expect(err).NotTo(HaveOccurred())
			e := rules.NewEngine(built, s, rules.WithRetention(time.Minute, 100))
			ctx := context.Background()
			for i := 0; i < 40; i++ {
				s.Step(time.Second)
				q, _ := s.GetActiveQueries(ctx)
				t, _ := s.GetTransactions(ctx)
				l, _ := s.GetLocks(ctx)
				e.Evaluate(ctx, watch.Snapshot{At: time.Now(), Queries: q, Transactions: t, Locks: l})
			}
			names := map[string]bool{}
			for _, v := range e.RecentViolations() {
				names[v.RuleName] = true
				Expect(v.DryRun).To(BeTrue())
			}
			Expect(names).To(HaveKey("idle-in-txn-20s"))
			Expect(names).To(HaveKey("long-lock-wait-15s"))
			Expect(s.Terminated()).To(BeZero(), "a dry run does not act")
		})
	})

	Describe("the session", func() {
		It("is a demo session with the rules, a source that is the simulation, and no leftovers", func() {
			ids := gleak.Goroutines()
			sess, err := demo.NewSession(1, 0)
			Expect(err).NotTo(HaveOccurred())
			Expect(sess.Demo).To(BeTrue())
			Expect(sess.Name).To(Equal(demo.ProfileName))
			Expect(sess.Engine()).NotTo(BeNil())
			Expect(sess.Engine().RuleCount()).To(Equal(3))
			sess.Start()
			Eventually(func() bool { _, ok := sess.Poller.Latest(); return ok }).Should(BeTrue())
			snap, _ := sess.Poller.Latest()
			Expect(snap.Err()).NotTo(HaveOccurred())
			Expect(sess.Health.Status().State).To(Equal(health.Healthy))
			Expect(sess.Close()).To(Succeed())
			Eventually(gleak.Goroutines).ShouldNot(gleak.HaveLeaked(ids))
		})

		It("advances on its own, a virtual second per real second", func() {
			s := demo.New(1)
			stop := s.Drive(10 * time.Millisecond)
			start := s.Ticks()
			Eventually(s.Ticks).Should(BeNumerically(">=", start+3))
			stop()
			stop()
			after := s.Ticks()
			Consistently(s.Ticks, 50*time.Millisecond).Should(Equal(after))
		})
	})

	It("cannot reach a network, a database driver or the user's config", func() {
		files, err := filepath.Glob("*.go")
		Expect(err).NotTo(HaveOccurred())
		fset := token.NewFileSet()
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
			Expect(err).NotTo(HaveOccurred())
			for _, imp := range parsed.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				Expect(path).NotTo(HavePrefix("net"), f)
				Expect(path).NotTo(HavePrefix("os"), f)
				Expect(path).NotTo(ContainSubstring("pgx"), f)
				Expect(path).NotTo(HaveSuffix("/internal/connect"), f)
			}
		}
	})
})
