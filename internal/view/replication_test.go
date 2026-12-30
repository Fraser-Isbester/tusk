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

func i64(n int64) *int64                 { return &n }
func dur(d time.Duration) *time.Duration { return &d }

// allText is everything the shown panes display.
func (v *Replication) allText() string {
	out := make([]string, 0, len(v.stack.shown))
	for _, p := range v.stack.shown {
		out = append(out, p.text())
	}
	return strings.Join(out, "\n")
}

// focusRow puts the cursor on the row of p whose first cell is text.
func (v *Replication) focusRow(p *pane, text string) {
	GinkgoHelper()
	row := rowWith(p.t, text)
	Expect(row).To(BeNumerically(">=", 0), text)
	v.stack.cur = p
	p.t.Select(row, 0)
}

// rowWith is the table row whose first cell is text, or -1.
func rowWith(t *tview.Table, text string) int {
	for r := 0; r < t.GetRowCount(); r++ {
		if t.GetCell(r, 0).Text == text {
			return r
		}
	}
	return -1
}

func rowColor(t *tview.Table, row int) tcell.Color {
	fg, _, _ := t.GetCell(row, 0).Style.Decompose()
	return fg
}

func replica(app string, pid int) client.ReplicaInfo {
	return client.ReplicaInfo{
		PID: pid, App: app, User: "repl", ClientAddr: "10.0.0.7", State: "streaming", SyncState: "async",
		SentLagBytes: i64(0), WriteLagBytes: i64(0), FlushLagBytes: i64(0), ReplayLagBytes: i64(2048),
		WriteLag: dur(time.Millisecond), FlushLag: dur(2 * time.Millisecond), ReplayLag: dur(40 * time.Millisecond),
	}
}

func slot(name string, active bool, retained int64) client.ReplicationSlot {
	return client.ReplicationSlot{
		Name: name, Type: "physical", Active: active, RetainedBytes: i64(retained), WALStatus: "reserved",
	}
}

var _ = Describe("replication presentation logic", func() {
	DescribeTable("lagBytes and lagTime keep NULL apart from zero",
		func(got, want string) { Expect(got).To(Equal(want)) },
		Entry("unknown bytes", render.LagBytes(nil), "-"),
		Entry("zero bytes", render.LagBytes(i64(0)), "0 B"),
		Entry("some bytes", render.LagBytes(i64(3*render.MiB)), "3.0 MB"),
		Entry("unknown time", render.LagTime(nil), "-"),
		Entry("zero time", render.LagTime(dur(0)), "0ms"),
		Entry("some time", render.LagTime(dur(90*time.Second)), "1m30s"),
	)

	DescribeTable("slotLevel highlights inactive slots that retain WAL",
		func(s client.ReplicationSlot, want render.Level) { Expect(render.SlotLevel(s)).To(Equal(want)) },
		Entry("active and current", slot("a", true, 1*render.MiB), render.LevelOK),
		Entry("active, far behind", slot("a", true, 2*render.GiB), render.LevelWarn),
		Entry("active, very far behind", slot("a", true, 11*render.GiB), render.LevelCrit),
		Entry("inactive, retaining nothing", slot("a", false, 0), render.LevelOK),
		Entry("inactive, retaining some", slot("a", false, 1*render.MiB), render.LevelWarn),
		Entry("inactive, retaining a gigabyte", slot("a", false, 1*render.GiB), render.LevelCrit),
		Entry("inactive with no restart_lsn", client.ReplicationSlot{Name: "a"}, render.LevelOK),
		Entry("unreserved is about to lose WAL", client.ReplicationSlot{Name: "a", Active: true, WALStatus: "unreserved", RetainedBytes: i64(1)}, render.LevelCrit),
		Entry("lost", client.ReplicationSlot{Name: "a", WALStatus: "lost"}, render.LevelCrit),
		Entry("invalidated", client.ReplicationSlot{Name: "a", InvalidationReason: "wal_removed"}, render.LevelCrit),
	)

	DescribeTable("replicaLevel rates state and lag",
		func(mod func(*client.ReplicaInfo), want render.Level) {
			r := replica("r", 1)
			mod(&r)
			Expect(render.ReplicaLevel(r)).To(Equal(want))
		},
		Entry("streaming and caught up", func(*client.ReplicaInfo) {}, render.LevelOK),
		Entry("catching up", func(r *client.ReplicaInfo) { r.State = "catchup" }, render.LevelWarn),
		Entry("behind by bytes", func(r *client.ReplicaInfo) { r.ReplayLagBytes = i64(100 * render.MiB) }, render.LevelWarn),
		Entry("far behind by bytes", func(r *client.ReplicaInfo) { r.SentLagBytes = i64(2 * render.GiB) }, render.LevelCrit),
		Entry("slow by time", func(r *client.ReplicaInfo) { r.ReplayLag = dur(time.Minute) }, render.LevelWarn),
		Entry("very slow by time", func(r *client.ReplicaInfo) { r.FlushLag = dur(10 * time.Minute) }, render.LevelCrit),
		Entry("hidden is not rated", func(r *client.ReplicaInfo) { *r = client.ReplicaInfo{PID: 1, Hidden: true} }, render.LevelOK),
		Entry("lags the server did not report", func(r *client.ReplicaInfo) {
			r.SentLagBytes, r.WriteLagBytes, r.FlushLagBytes, r.ReplayLagBytes = nil, nil, nil, nil
			r.WriteLag, r.FlushLag, r.ReplayLag = nil, nil, nil
		}, render.LevelOK),
	)

	DescribeTable("standbyLevel",
		func(sb client.StandbyStatus, want render.Level) { Expect(render.StandbyLevel(sb)).To(Equal(want)) },
		Entry("streaming", client.StandbyStatus{HasReceiver: true, Pause: client.ReplayRunning, GapBytes: i64(0)}, render.LevelOK),
		Entry("paused", client.StandbyStatus{HasReceiver: true, Pause: client.ReplayPaused}, render.LevelCrit),
		Entry("pause requested", client.StandbyStatus{HasReceiver: true, Pause: client.ReplayPauseRequested}, render.LevelWarn),
		Entry("no receiver", client.StandbyStatus{Pause: client.ReplayRunning}, render.LevelWarn),
		Entry("a gap", client.StandbyStatus{HasReceiver: true, Pause: client.ReplayRunning, GapBytes: i64(100 * render.MiB)}, render.LevelWarn),
		Entry("a large gap", client.StandbyStatus{HasReceiver: true, Pause: client.ReplayRunning, GapBytes: i64(2 * render.GiB)}, render.LevelCrit),
	)

	It("sorts slots by retained WAL, largest first, slots retaining nothing last, ties by name", func() {
		in := []client.ReplicationSlot{
			{Name: "none-b"}, slot("small", true, 10), slot("big", false, 5*render.GiB), {Name: "none-a"}, slot("tie-b", true, 10), slot("tie-a", true, 10),
		}
		names := make([]string, 0, len(in))
		for _, s := range render.SortSlots(in) {
			names = append(names, s.Name)
		}
		Expect(names).To(Equal([]string{"big", "small", "tie-a", "tie-b", "none-a", "none-b"}))
		Expect(in[0].Name).To(Equal("none-b"), "the input is not reordered")
	})

	DescribeTable("replayDelayText does not call an idle primary lag",
		func(sb client.StandbyStatus, want string) { Expect(render.ReplayDelayText(sb)).To(Equal(want)) },
		Entry("nothing replayed yet", client.StandbyStatus{}, "-"),
		Entry("small delay, caught up", client.StandbyStatus{ReplayDelay: dur(2 * time.Second), GapBytes: i64(0)}, "2.0s"),
		Entry("old delay, caught up: probably an idle primary", client.StandbyStatus{ReplayDelay: dur(10 * time.Minute), GapBytes: i64(0)}, "10m0s (idle?)"),
		Entry("old delay with WAL waiting: real lag", client.StandbyStatus{ReplayDelay: dur(10 * time.Minute), GapBytes: i64(1 * render.MiB)}, "10m0s"),
		Entry("old delay, gap unknown", client.StandbyStatus{ReplayDelay: dur(10 * time.Minute)}, "10m0s"),
	)

	It("names a walsender by its application, else its pid", func() {
		Expect(render.ReplicaName(client.ReplicaInfo{PID: 7, App: "node2"})).To(Equal("node2"))
		Expect(render.ReplicaName(client.ReplicaInfo{PID: 7})).To(Equal("pid 7"))
	})
})

var _ = Describe("replication view", func() {
	var (
		mu     sync.Mutex
		status *client.ReplicationStatus
		err    error
		rec    *recorder
		v      *Replication
	)
	set := func(f func()) { mu.Lock(); defer mu.Unlock(); f() }
	cycle := func() { v.refresh(); v.render() }
	text := func() string { return v.allText() }

	primary := func() *client.ReplicationStatus {
		return &client.ReplicationStatus{
			Replicas: []client.ReplicaInfo{replica("node2", 201), replica("node3", 202)},
			Slots: []client.ReplicationSlot{
				slot("active_slot", true, 1*render.MiB),
				slot("stuck_slot", false, 3*render.GiB),
				slot("idle_slot", false, 20*render.MiB),
			},
		}
	}
	standby := func() *client.ReplicationStatus {
		return &client.ReplicationStatus{
			InRecovery: true,
			Standby: &client.StandbyStatus{
				HasReceiver: true, ReceiverPID: 77, Status: "streaming", SenderHost: "10.0.0.1", SenderPort: 5432, SlotName: "node2_slot",
				ReceiveLSN: "0/5000060", ReplayLSN: "0/5000028", GapBytes: i64(56), ReplayDelay: dur(3 * time.Second), Pause: client.ReplayRunning,
				LastMsgReceipt: ptrTime(time.Now().Add(-2 * time.Second)),
			},
		}
	}

	BeforeEach(func() {
		rec = &recorder{}
		set(func() { status, err = primary(), nil })
		v = NewReplicationView(&clienttest.Fake{}, nil)
		v.SetHealth(rec)
		v.SetFetch(func(context.Context) (*client.ReplicationStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			return status, err
		})
	})

	Describe("on a primary", func() {
		BeforeEach(cycle)

		It("lists each standby with its state, positions and lag", func() {
			Expect(text()).To(And(
				ContainSubstring("REPLICAS (2)"),
				ContainSubstring("node2 | 201 | 10.0.0.7 | streaming | async | 0 B | 0 B | 0 B | 2.0 KB | 1ms | 2ms | 40ms"),
			))
		})

		It("lists slots with the largest retained WAL first and highlights the inactive ones", func() {
			stuck, idle, active := rowWith(v.slots.t, "stuck_slot"), rowWith(v.slots.t, "idle_slot"), rowWith(v.slots.t, "active_slot")
			Expect(stuck).To(BeNumerically(">", 0))
			Expect(stuck).To(BeNumerically("<", idle))
			Expect(idle).To(BeNumerically("<", active))
			Expect(rowColor(v.slots.t, stuck)).To(Equal(theme.ColorRed), "an inactive slot holding gigabytes")
			Expect(rowColor(v.slots.t, idle)).To(Equal(theme.ColorYellow))
			Expect(rowColor(v.slots.t, active)).To(Equal(theme.ColorFg))
			Expect(text()).To(ContainSubstring("stuck_slot | physical | - | no | 3.0 GB | reserved"))
		})

		It("counts standbys and slots", func() {
			Expect(v.ItemCount()).To(Equal(5))
			Expect(v.replicas.t.GetTitle()).NotTo(ContainSubstring("STALE"))
		})

		It("reports a refresh to the health reporter", func() {
			n, got := rec.latest("replication")
			Expect(n).To(Equal(1))
			Expect(got).NotTo(HaveOccurred())
		})

		It("renders no standby section on a primary", func() {
			Expect(text()).NotTo(ContainSubstring("STANDBY"))
		})

		It("shows slots under an empty replica list", func() {
			set(func() { status.Replicas = nil })
			cycle()
			Expect(text()).To(And(ContainSubstring("No standbys connected"), ContainSubstring("stuck_slot")))
			Expect(text()).NotTo(ContainSubstring("No replication configured"))
		})

		It("shows hidden walsenders as hidden with the privilege hint, never as zeros", func() {
			set(func() { status.Replicas = []client.ReplicaInfo{{PID: 300, App: "walreceiver", Hidden: true}} })
			cycle()
			row := rowWith(v.replicas.t, "walreceiver")
			Expect(row).To(BeNumerically(">", 0))
			var cells []string
			for c := 0; c < v.replicas.t.GetColumnCount(); c++ {
				cells = append(cells, v.replicas.t.GetCell(row, c).Text)
			}
			Expect(cells).To(ContainElement("hidden"))
			Expect(cells).NotTo(ContainElement("0 B"))
			Expect(text()).To(ContainSubstring("pg_monitor"))
			Expect(rowColor(v.replicas.t, row)).To(Equal(render.ColorMuted))
		})

		It("shows an unreported lag as a dash", func() {
			set(func() {
				r := replica("fresh", 401)
				r.State = "startup"
				r.SentLagBytes, r.WriteLagBytes, r.FlushLagBytes, r.ReplayLagBytes = nil, nil, nil, nil
				r.WriteLag, r.FlushLag, r.ReplayLag = nil, nil, nil
				status.Replicas = []client.ReplicaInfo{r}
			})
			cycle()
			Expect(text()).To(ContainSubstring("fresh | 401 | 10.0.0.7 | startup | async | - | - | - | - | - | - | -"))
		})

		It("shows an invalidated slot's reason, and when a 17+ slot went inactive", func() {
			since := time.Now().Add(-3 * time.Hour)
			set(func() {
				status.Slots = []client.ReplicationSlot{{Name: "dead", Type: "logical", Plugin: "pgoutput", Database: "app", InvalidationReason: "wal_removed", InactiveSince: &since}}
			})
			cycle()
			Expect(text()).To(And(ContainSubstring("invalidated: wal_removed"), ContainSubstring("3h ago"), ContainSubstring("logical")))
			Expect(rowColor(v.slots.t, rowWith(v.slots.t, "dead"))).To(Equal(theme.ColorRed))
		})
	})

	Describe("on a standby", func() {
		BeforeEach(func() { set(func() { status = standby() }); cycle() })

		It("shows the receiver, the received vs replayed gap and the replay delay", func() {
			Expect(text()).To(And(
				ContainSubstring("STANDBY"),
				ContainSubstring("WAL receiver (pid 77) | streaming | 10.0.0.1:5432 | node2_slot | 0/5000060 | 0/5000028 | 56 B | 3.0s | running | 2s ago"),
			))
			Expect(rowColor(v.standby.t, rowWith(v.standby.t, "WAL receiver (pid 77)"))).To(Equal(theme.ColorFg))
		})

		It("explains that replay delay is meaningless against an idle primary", func() {
			Expect(text()).To(And(ContainSubstring("REPLAY DELAY"), ContainSubstring("idle")))
		})

		It("is not an empty state, and has no replica section when nothing is cascaded", func() {
			Expect(text()).NotTo(ContainSubstring("No replication configured"))
			Expect(text()).NotTo(ContainSubstring("REPLICAS"))
			Expect(v.ItemCount()).To(Equal(1))
		})

		It("flags paused replay", func() {
			set(func() { status.Standby.Pause = client.ReplayPaused })
			cycle()
			Expect(text()).To(ContainSubstring("PAUSED"))
			Expect(rowColor(v.standby.t, rowWith(v.standby.t, "WAL receiver (pid 77)"))).To(Equal(theme.ColorRed))
		})

		It("says so when no WAL receiver runs", func() {
			set(func() { status.Standby = &client.StandbyStatus{Pause: client.ReplayRunning, ReplayLSN: "0/1000000"} })
			cycle()
			Expect(text()).To(And(ContainSubstring("no WAL receiver"), ContainSubstring("No WAL receiver is running")))
		})

		It("marks a replay delay on a caught-up standby as probably idle", func() {
			set(func() { status.Standby.GapBytes, status.Standby.ReplayDelay = i64(0), dur(20*time.Minute) })
			cycle()
			Expect(text()).To(ContainSubstring("20m0s (idle?)"))
		})

		It("shows a hidden receiver as hidden with the privilege hint", func() {
			set(func() {
				status.Standby = &client.StandbyStatus{HasReceiver: true, ReceiverHidden: true, ReceiverPID: 9, ReplayLSN: "0/1", Pause: client.ReplayRunning}
			})
			cycle()
			Expect(text()).To(And(ContainSubstring("hidden"), ContainSubstring("pg_monitor")))
			Expect(text()).NotTo(ContainSubstring("No WAL receiver is running"))
		})

		It("lists cascaded downstream replicas, measured against this standby", func() {
			set(func() { status.Replicas = []client.ReplicaInfo{replica("cascade", 500)} })
			cycle()
			Expect(text()).To(And(ContainSubstring("DOWNSTREAM REPLICAS (1)"), ContainSubstring("cascade")))
		})
	})

	Describe("with nothing to show", func() {
		It("says no replication is configured, apart from a failure", func() {
			set(func() { status = &client.ReplicationStatus{} })
			cycle()
			Expect(text()).To(ContainSubstring("No replication configured"))
			Expect(text()).NotTo(ContainSubstring("Cannot load"))
			Expect(v.replicas.t.GetTitle()).NotTo(ContainSubstring("ERROR"))
			Expect(v.ItemCount()).To(BeZero())
			Expect(v.selectedKey()).To(BeEmpty(), "the explanation is not a row")
			n, got := rec.latest("replication")
			Expect(n).To(Equal(1))
			Expect(got).NotTo(HaveOccurred())
		})

		It("shows the error, not the empty state, when the first load fails", func() {
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(text()).To(ContainSubstring("Cannot load"))
			Expect(text()).NotTo(ContainSubstring("No replication configured"))
			Expect(v.ItemCount()).To(BeZero())
			_, got := rec.latest("replication")
			Expect(got).To(MatchError(io.ErrUnexpectedEOF))
		})

		It("shows nothing, not the empty state, before the first fetch", func() {
			v.render()
			Expect(text()).NotTo(ContainSubstring("No replication configured"))
		})
	})

	Describe("when a fetch fails after rows loaded", func() {
		It("keeps the last good rows, marks them stale and recovers", func() {
			cycle()
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(text()).To(ContainSubstring("stuck_slot"))
			Expect(v.replicas.t.GetTitle()).To(And(ContainSubstring("STALE"), ContainSubstring("connection lost")))
			Expect(v.replicas.t.GetBorderColor()).To(Equal(theme.ColorRed))
			Expect(v.slots.t.GetBorderColor()).To(Equal(theme.ColorRed), "every pane shows the failure")
			Expect(v.ItemCount()).To(Equal(5))

			set(func() {
				err, status = nil, &client.ReplicationStatus{Replicas: []client.ReplicaInfo{replica("node2", 201)}}
			})
			cycle()
			Expect(text()).NotTo(ContainSubstring("stuck_slot"))
			Expect(v.replicas.t.GetTitle()).NotTo(ContainSubstring("STALE"))
			Expect(v.replicas.t.GetBorderColor()).To(Equal(theme.ColorBorder))
		})

		It("does not turn an outage into the empty state", func() {
			set(func() { status = &client.ReplicationStatus{} })
			cycle()
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(v.replicas.t.GetTitle()).To(ContainSubstring("STALE"))
		})
	})

	Describe("selection", func() {
		BeforeEach(cycle)

		It("follows the slot, not the row number, when the sort order changes", func() {
			v.focusRow(v.slots, "idle_slot")
			Expect(v.selectedKey()).To(Equal("slot/idle_slot"))

			// idle_slot now retains the most WAL, and moves up the list.
			set(func() {
				status.Slots = []client.ReplicationSlot{slot("active_slot", true, 1*render.MiB), slot("stuck_slot", false, 3*render.GiB), slot("idle_slot", false, 9*render.GiB)}
			})
			cycle()
			Expect(v.selectedKey()).To(Equal("slot/idle_slot"))
			Expect(rowWith(v.slots.t, "idle_slot")).To(BeNumerically("<", rowWith(v.slots.t, "stuck_slot")))
		})

		It("follows a standby when another connects above it", func() {
			v.focusRow(v.replicas, "node3")
			Expect(v.selectedKey()).To(Equal("replica/202"))
			set(func() { status.Replicas = append([]client.ReplicaInfo{replica("aaa", 100)}, status.Replicas...) })
			cycle()
			Expect(v.selectedKey()).To(Equal("replica/202"))
		})

		It("keeps the row through failure and recovery", func() {
			v.focusRow(v.slots, "stuck_slot")
			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(v.selectedKey()).To(Equal("slot/stuck_slot"))
			set(func() { err = nil })
			cycle()
			Expect(v.selectedKey()).To(Equal("slot/stuck_slot"))
		})

		It("lands on a real row, never a header, when the selected row disappears", func() {
			v.focusRow(v.slots, "idle_slot")
			set(func() { status.Slots = []client.ReplicationSlot{slot("active_slot", true, 1*render.MiB)} })
			cycle()
			Expect(v.selectedKey()).NotTo(BeEmpty())
		})

		It("starts on an item, not on a section title", func() {
			Expect(v.selectedKey()).NotTo(BeEmpty())
		})
	})

	Describe("panes", func() {
		BeforeEach(cycle)
		tab := func(p *pane, key tcell.Key) {
			GinkgoHelper()
			Expect(p.t.GetInputCapture()(tcell.NewEventKey(key, 0, tcell.ModNone))).To(BeNil(), "the key is consumed")
		}

		It("shows a primary's replicas and slots as separate panes, with the replicas holding the cursor", func() {
			Expect(v.stack.shown).To(Equal([]*pane{v.replicas, v.slots}))
			Expect(v.Table()).To(BeIdenticalTo(v.replicas.t))
			Expect(v.Primitive()).To(BeIdenticalTo(v.stack.root))
		})

		It("moves the cursor between panes with Tab and Shift-Tab, wrapping around", func() {
			tab(v.replicas, tcell.KeyTab)
			Expect(v.Table()).To(BeIdenticalTo(v.slots.t))
			Expect(v.selectedKey()).To(HavePrefix("slot/"))
			tab(v.slots, tcell.KeyTab)
			Expect(v.Table()).To(BeIdenticalTo(v.replicas.t))
			tab(v.replicas, tcell.KeyBacktab)
			Expect(v.Table()).To(BeIdenticalTo(v.slots.t))
		})

		It("marks the pane with the cursor, and leaves a failure's red border alone", func() {
			Expect(v.replicas.t.GetBorderColor()).To(Equal(theme.ColorLogo))
			Expect(v.slots.t.GetBorderColor()).To(Equal(theme.ColorBorder))
			tab(v.replicas, tcell.KeyTab)
			Expect(v.replicas.t.GetBorderColor()).To(Equal(theme.ColorBorder))
			Expect(v.slots.t.GetBorderColor()).To(Equal(theme.ColorLogo))

			set(func() { err = io.ErrUnexpectedEOF })
			cycle()
			Expect(v.slots.t.GetBorderColor()).To(Equal(theme.ColorRed))
			tab(v.slots, tcell.KeyTab)
			Expect(v.replicas.t.GetBorderColor()).To(Equal(theme.ColorRed))
		})

		It("keeps the cursor in the pane it was in across a refresh", func() {
			tab(v.replicas, tcell.KeyTab)
			cycle()
			Expect(v.Table()).To(BeIdenticalTo(v.slots.t))
		})

		It("hands the cursor to a pane that is still shown when its own pane goes away", func() {
			tab(v.replicas, tcell.KeyTab)
			set(func() { status.Slots = nil })
			cycle()
			Expect(v.stack.shown).To(Equal([]*pane{v.replicas}))
			Expect(v.Table()).To(BeIdenticalTo(v.replicas.t))
			Expect(v.selectedKey()).To(HavePrefix("replica/"))
		})

		It("does not move on Tab when there is only one pane", func() {
			set(func() { status.Slots = nil })
			cycle()
			tab(v.replicas, tcell.KeyTab)
			Expect(v.Table()).To(BeIdenticalTo(v.replicas.t))
		})

		It("starts a standby's cursor in the standby pane, above its cascaded replicas", func() {
			fetch := v.fetch
			v = NewReplicationView(&clienttest.Fake{}, nil)
			v.SetFetch(fetch)
			set(func() { status = standby(); status.Replicas = []client.ReplicaInfo{replica("cascade", 500)} })
			cycle()
			Expect(v.stack.shown).To(Equal([]*pane{v.standby, v.replicas}))
			Expect(v.Table()).To(BeIdenticalTo(v.standby.t))
			Expect(v.selectedKey()).To(Equal("standby"))
		})
	})

	Describe("filtering", func() {
		BeforeEach(cycle)

		It("keeps matching rows across sections and drops empty sections", func() {
			v.SetFilter("stuck")
			Expect(text()).To(ContainSubstring("stuck_slot"))
			Expect(text()).NotTo(ContainSubstring("idle_slot"))
			Expect(text()).NotTo(ContainSubstring("node2"))
			Expect(text()).NotTo(ContainSubstring("REPLICAS"))
			Expect(v.selectedKey()).To(Equal("slot/stuck_slot"))
		})

		It("matches a standby by client address", func() {
			v.SetFilter("10.0.0.7")
			Expect(text()).To(And(ContainSubstring("node2"), ContainSubstring("node3")))
			Expect(text()).NotTo(ContainSubstring("stuck_slot"))
		})

		It("says so when nothing matches", func() {
			v.SetFilter("zzz")
			Expect(text()).To(ContainSubstring("No rows match the filter"))
			Expect(text()).NotTo(ContainSubstring("No replication configured"))
			Expect(v.selectedKey()).To(BeEmpty())
		})

		It("does not hide the standby row behind an unrelated filter on a primary", func() {
			set(func() { status = standby() })
			cycle()
			v.SetFilter("node2_slot")
			Expect(text()).To(ContainSubstring("WAL receiver"))
			v.SetFilter("zzz")
			Expect(text()).To(ContainSubstring("No rows match the filter"))
		})
	})

	It("escapes brackets in names so they render verbatim", func() {
		set(func() { status.Slots = []client.ReplicationSlot{slot("[red]x", false, 1)} })
		cycle()
		cell := v.slots.t.GetCell(rowWith(v.slots.t, render.EscapeTags("[red]x")), 0)
		Expect(cell.Text).To(Equal(render.EscapeTags("[red]x")))
		Expect(cell.Text).NotTo(Equal("[red]x"), "a raw bracket would be read as a color tag")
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
			v = NewReplicationView(&clienttest.Fake{}, r)
			fetched = make(chan struct{}, 16)
			v.SetFetch(func(context.Context) (*client.ReplicationStatus, error) {
				fetched <- struct{}{}
				return &client.ReplicationStatus{}, nil
			})
			app = tview.NewApplication().SetScreen(tcell.NewSimulationScreen("UTF-8"))
			app.SetRoot(v.Table(), true)
			appDone := make(chan struct{})
			go func() { defer close(appDone); _ = app.Run() }()
			DeferCleanup(func() { v.Stop(); app.Stop(); <-appDone })

			v.Start(app)
			Eventually(fetched).WithTimeout(wait).Should(Receive(), "initial load")
		})

		It("polls every 5s, never faster than the shared interval", func() {
			Expect(timers.Count()).To(Equal(1))
			Expect(timers.Period(0)).To(Equal(5 * time.Second))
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

func ptrTime(t time.Time) *time.Time { return &t }
