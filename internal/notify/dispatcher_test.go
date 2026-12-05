package notify_test

import (
	"fmt"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("Dispatcher", func() {
	var (
		clk *fakeClock
		rec *recorder
		// vios memoizes one violation (with its own id) per rule and pid.
		vios map[string]rules.Violation
	)
	BeforeEach(func() {
		clk, rec = newFakeClock(), newRecorder()
		vios = map[string]rules.Violation{}
	})

	// fresh starts a new violation on the same rule and pid.
	key := func(rule string, pid int) string { return fmt.Sprintf("%s/%d", rule, pid) }
	vio := func(rule string, pid int) rules.Violation {
		if v, ok := vios[key(rule, pid)]; ok {
			return v
		}
		v := storedViolation(rule, pid, false)
		vios[key(rule, pid)] = v
		return v
	}
	fresh := func(rule string, pid int) { delete(vios, key(rule, pid)) }
	emit := func(d *notify.Dispatcher, kind rules.EventKind, rule string, pid int) {
		d.ViolationEvent(vio(rule, pid), event(kind))
	}
	sent := func(d *notify.Dispatcher, rule string, pid int) { emit(d, rules.EventSent, rule, pid) }
	delivered := func(n string) func() int { return func() int { return rec.Get(n, "delivered") } }

	Describe("event filtering", func() {
		It("delivers only sent and error by default", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))

			for _, k := range []rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventCooldown, rules.EventClosed, rules.EventSent, rules.EventError} {
				d.ViolationEvent(violation("r", 1, false), event(k))
			}
			// offer is synchronous and the queue is FIFO, so once the last
			// event (error) is delivered nothing earlier can still arrive.
			Eventually(delivered("n")).Should(Equal(2))
			Expect([]string{f.Messages()[0].Event, f.Messages()[1].Event}).To(Equal([]string{"sent", "error"}))
		})

		It("delivers dry_run and closed when asked, and only the dry-run action event of a dry-run rule", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, []string{"dry_run", "closed"}, 0, 0))

			d.ViolationEvent(violation("r", 1, false), event(rules.EventAction)) // live rule: not a dry run
			d.ViolationEvent(violation("r", 2, true), event(rules.EventDetected))
			manual := event(rules.EventAction)
			manual.Manual = true
			d.ViolationEvent(violation("r", 3, true), manual) // manual action executes for real
			d.ViolationEvent(violation("r", 4, true), event(rules.EventAction))
			d.ViolationEvent(violation("r", 5, true), event(rules.EventClosed))

			Eventually(f.PIDs).Should(Equal([]int{4, 5})) // pid 5 is last: nothing queued before it was skipped
			Expect(f.Messages()[0].Event).To(Equal("dry_run"))
			Expect(f.Messages()[0].Record.DryRun).To(BeTrue())
		})

		It("ignores rules that do not reference the notifier", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			sent(d, "other", 1)
			sent(d, "r", 2) // sentinel: processed after anything wrongly queued for "other"
			Eventually(delivered("n")).Should(Equal(1))
			Expect(f.PIDs()).To(Equal([]int{2}))
			Expect(rec.Get("n", "suppressed")).To(BeZero())
		})
	})

	Describe("queue", func() {
		It("drops the oldest when full, counts it, and never blocks the caller", func() {
			f := &fakeNotifier{started: make(chan struct{}, 16), gate: make(chan struct{})}
			d := newDispatcher(clk, rec, 3)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))

			sent(d, "r", 1)
			Eventually(f.started).Should(Receive()) // worker is now stuck delivering pid 1
			for pid := 2; pid <= 6; pid++ {
				sent(d, "r", pid) // would hang here if enqueue blocked
			}
			Expect(rec.Get("n", "dropped")).To(Equal(2))
			Expect(rec.Queue("n")).To(Equal(3))

			close(f.gate)
			Eventually(delivered("n")).Should(Equal(4))
			Expect(f.PIDs()).To(Equal([]int{1, 4, 5, 6}), "pids 2 and 3, the oldest queued, were dropped")
			Eventually(func() int { return rec.Queue("n") }).Should(BeZero())
		})
	})

	Describe("rate limiting", func() {
		var (
			f *fakeNotifier
			d *notify.Dispatcher
		)
		setup := func(dedupe, minInterval time.Duration, on ...string) {
			if len(on) == 0 {
				on = []string{"sent", "error"}
			}
			f = &fakeNotifier{}
			d = newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, on, dedupe, minInterval))
		}

		It("suppresses repeats of the same violation and event inside the window", func() {
			setup(time.Minute, 0)
			sent(d, "r", 1)
			sent(d, "r", 1)
			sent(d, "r", 2)                   // another backend is not a repeat
			emit(d, rules.EventError, "r", 1) // nor is another event kind
			Eventually(delivered("n")).Should(Equal(3))
			Expect(rec.Get("n", "suppressed")).To(Equal(1))

			clk.Advance(59 * time.Second)
			sent(d, "r", 1)
			Expect(rec.Get("n", "suppressed")).To(Equal(2))

			clk.Advance(time.Second)
			sent(d, "r", 1)
			Eventually(delivered("n")).Should(Equal(4))
		})

		It("does not hide a new violation on a reused pid", func() {
			setup(time.Minute, 0)
			sent(d, "r", 7)
			fresh("r", 7) // the backend re-offends: same rule and pid, new violation
			sent(d, "r", 7)
			Eventually(delivered("n")).Should(Equal(2))
			Expect(rec.Get("n", "suppressed")).To(BeZero())
		})

		It("is disabled by dedupe 0", func() {
			setup(0, 0)
			for range 5 {
				sent(d, "r", 1)
			}
			Eventually(delivered("n")).Should(Equal(5))
			Expect(rec.Get("n", "suppressed")).To(BeZero())
		})

		It("enforces min_interval on detected and closed across rules and pids", func() {
			setup(0, 10*time.Second, "detected", "closed")
			emit(d, rules.EventDetected, "r", 1)
			emit(d, rules.EventDetected, "r", 2)
			emit(d, rules.EventClosed, "r", 1)
			Eventually(delivered("n")).Should(Equal(1))
			Expect(rec.Get("n", "suppressed")).To(Equal(2))
			clk.Advance(10 * time.Second)
			emit(d, rules.EventDetected, "r", 3)
			Eventually(delivered("n")).Should(Equal(2))
			Expect(f.PIDs()).To(Equal([]int{1, 3}))
		})

		It("never applies min_interval to the outcome of an action", func() {
			setup(0, time.Hour, "detected", "sent", "error")
			emit(d, rules.EventDetected, "r", 1)
			emit(d, rules.EventSent, "r", 1)
			emit(d, rules.EventError, "r", 2)
			emit(d, rules.EventDetected, "r", 2) // a second detected inside the interval is still limited
			Eventually(delivered("n")).Should(Equal(3))
			Expect(rec.Get("n", "suppressed")).To(Equal(1))
			msgs := f.Messages()
			events := make([]string, 0, len(msgs))
			for _, m := range msgs {
				events = append(events, m.Event)
			}
			Expect(events).To(Equal([]string{"detected", "sent", "error"}))
		})

		It("does not let sent or error restart the min_interval for other events", func() {
			setup(0, 10*time.Second, "detected", "sent")
			emit(d, rules.EventDetected, "r", 1)
			clk.Advance(6 * time.Second)
			emit(d, rules.EventSent, "r", 1)
			clk.Advance(4 * time.Second) // 10s after the detected, 4s after the sent
			emit(d, rules.EventDetected, "r", 2)
			Eventually(delivered("n")).Should(Equal(3))
		})

		It("keeps separate state per notifier", func() {
			a, b := &fakeNotifier{}, &fakeNotifier{}
			d = newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			set := map[string]bool{"sent": true}
			d.Apply(notify.Plan{Profile: "prod",
				Specs: []notify.Spec{
					{Name: "a", Notifier: a, On: set, Dedupe: time.Minute},
					{Name: "b", Notifier: b, On: set, Dedupe: time.Minute},
				},
				Routes: map[string][]string{"r": {"a", "b"}},
			})
			sent(d, "r", 1)
			sent(d, "r", 1)
			Eventually(delivered("a")).Should(Equal(1))
			Eventually(delivered("b")).Should(Equal(1))
			Expect(rec.Get("a", "suppressed")).To(Equal(1))
			Expect(rec.Get("b", "suppressed")).To(Equal(1))
		})
	})

	Describe("shutdown", func() {
		It("flushes queued messages before returning", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			for pid := 1; pid <= 20; pid++ {
				sent(d, "r", pid)
			}
			d.Shutdown()
			Expect(f.Messages()).To(HaveLen(20))
			Expect(rec.Get("n", "dropped")).To(BeZero())
		})

		It("gives up at the deadline, drops what is left, and logs how many", func() {
			logs := captureLogs()
			f := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})} // never released
			d := newDispatcher(clk, rec, 0)
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			sent(d, "r", 1)
			Eventually(f.started).Should(Receive())
			sent(d, "r", 2)
			sent(d, "r", 3)

			done := make(chan struct{})
			go func() { defer GinkgoRecover(); d.Shutdown(); close(done) }()
			Eventually(clk.Waiting).Should(Equal(1))
			Expect(done).NotTo(BeClosed(), "the flush deadline timer is pending, so Shutdown cannot have returned")
			clk.Advance(5 * time.Second)
			Eventually(done).Should(BeClosed())

			Expect(rec.Get("n", "dropped")).To(Equal(3), "one in flight, two queued")
			Expect(logs.String()).To(ContainSubstring("notifications dropped at shutdown"))
			Expect(logs.String()).To(ContainSubstring("count=3"))
			Expect(logs.String()).To(ContainSubstring("notifier=n"))
		})

		It("ignores events and plans after shutdown", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			d.Shutdown() // workers have exited by the time it returns, so this is race-free
			sent(d, "r", 1)
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			sent(d, "r", 2)
			Expect(f.Messages()).To(BeEmpty())
		})
	})

	Describe("Apply (reload)", func() {
		It("swaps notifiers and routes, flushing a removed notifier's queue before stopping it", func() {
			old := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("old", old, notify.DefaultOn, 0, 0))
			sent(d, "r", 1)
			Eventually(old.started).Should(Receive())
			sent(d, "r", 2) // queued behind the stuck delivery

			fresh := &fakeNotifier{}
			d.Apply(manualPlan("fresh", fresh, notify.DefaultOn, 0, 0))
			sent(d, "r", 3)
			Eventually(delivered("fresh")).Should(Equal(1))
			Expect(old.Messages()).To(BeEmpty())

			close(old.gate)
			Eventually(delivered("old")).Should(Equal(2))
			Expect(old.PIDs()).To(Equal([]int{1, 2}), "in-flight and queued messages are flushed; the new event went to the new notifier only")
			Expect(fresh.PIDs()).To(Equal([]int{3}))
			Expect(rec.added).To(Equal([]string{"old", "fresh"}))
		})

		It("keeps the queue of a notifier that stays, but uses its new definition", func() {
			first := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", first, notify.DefaultOn, 0, 0))
			sent(d, "r", 1)
			Eventually(first.started).Should(Receive())
			sent(d, "r", 2)

			second := &fakeNotifier{}
			d.Apply(manualPlan("n", second, notify.DefaultOn, 0, 0))
			close(first.gate)
			Eventually(delivered("n")).Should(Equal(2))
			Expect(first.PIDs()).To(Equal([]int{1}))
			Expect(second.PIDs()).To(Equal([]int{2}))
		})

		It("stops routing for a rule whose notify list was removed", func() {
			f := &fakeNotifier{}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", f, notify.DefaultOn, 0, 0))
			p := manualPlan("n", f, notify.DefaultOn, 0, 0)
			p.Routes = map[string][]string{"other": {"n"}} // "r" no longer notifies
			d.Apply(p)
			sent(d, "r", 1)
			sent(d, "other", 2) // sentinel through the same queue
			Eventually(f.PIDs).Should(Equal([]int{2}))
		})

		It("does not log a reload-retired notifier's lost messages as a shutdown", func() {
			logs := captureLogs()
			old := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})} // never released
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("old", old, notify.DefaultOn, 0, 0))
			sent(d, "r", 1)
			Eventually(old.started).Should(Receive())
			sent(d, "r", 2)

			d.Apply(manualPlan("fresh", &fakeNotifier{}, notify.DefaultOn, 0, 0))
			Eventually(clk.Waiting).Should(Equal(1)) // the retired worker's flush deadline
			clk.Advance(5 * time.Second)
			Eventually(func() int { return rec.Get("old", "dropped") }).Should(Equal(2))

			Expect(logs.String()).To(ContainSubstring("removed by reload"))
			Expect(logs.String()).NotTo(ContainSubstring("at shutdown"))
		})

		It("keeps the queue gauge of a re-added notifier away from the old worker still flushing", func() {
			old := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", old, notify.DefaultOn, 0, 0))
			sent(d, "r", 1)
			Eventually(old.started).Should(Receive())
			sent(d, "r", 2)
			sent(d, "r", 3)

			d.Apply(notify.Plan{Profile: "prod"}) // removed; the old worker keeps flushing
			fresh := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})}
			d.Apply(manualPlan("n", fresh, notify.DefaultOn, 0, 0)) // same name, new worker
			sent(d, "r", 4)
			Eventually(fresh.started).Should(Receive())
			sent(d, "r", 5)
			sent(d, "r", 6)
			Expect(rec.Queue("n")).To(Equal(2))

			close(old.gate)
			Eventually(delivered("n")).Should(Equal(3)) // all three old messages
			Expect(rec.Queue("n")).To(Equal(2), "the old worker draining must not overwrite the new worker's gauge")
			close(fresh.gate)
		})

		It("does not deliver queued messages for events a reload removed from on", func() {
			first := &fakeNotifier{started: make(chan struct{}, 8), gate: make(chan struct{})}
			d := newDispatcher(clk, rec, 0)
			DeferCleanup(stop(d, clk))
			d.Apply(manualPlan("n", first, []string{"sent", "error"}, 0, 0))
			sent(d, "r", 1)
			Eventually(first.started).Should(Receive())
			sent(d, "r", 2)                   // queued, then no longer wanted
			emit(d, rules.EventError, "r", 3) // queued, still wanted

			second := &fakeNotifier{}
			d.Apply(manualPlan("n", second, []string{"error"}, 0, 0))
			close(first.gate)
			Eventually(delivered("n")).Should(Equal(2))
			Eventually(func() int { return rec.Get("n", "suppressed") }).Should(Equal(1))
			Expect(first.PIDs()).To(Equal([]int{1}))
			Expect(second.PIDs()).To(Equal([]int{3}))
		})
	})

	It("is race-free under concurrent events and reloads", func() {
		f := &fakeNotifier{}
		d := newDispatcher(clk, rec, 8)
		DeferCleanup(stop(d, clk))
		plan := manualPlan("n", f, notify.DefaultOn, time.Second, time.Millisecond)
		d.Apply(plan)
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 200 {
					d.ViolationEvent(violation("r", g*1000+i, false), event(rules.EventSent))
					if i%50 == 0 {
						d.Apply(plan)
					}
					clk.Advance(time.Millisecond)
				}
			}()
		}
		wg.Wait()
	})
})
