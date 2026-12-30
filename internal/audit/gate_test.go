package audit_test

import (
	"bytes"
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// faultyFile is a writer with independently injectable write and fsync
// failures. Bytes that "reach the disk" are only those written and then
// successfully synced, mirroring what Authorize promises.
type faultyFile struct {
	buf       bytes.Buffer
	writeErr  error
	syncErr   error
	writes    int
	syncs     int
	syncedLen int
}

func (f *faultyFile) Write(p []byte) (int, error) {
	f.writes++
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.buf.Write(p)
}

func (f *faultyFile) Sync() error {
	f.syncs++
	if f.syncErr != nil {
		return f.syncErr
	}
	f.syncedLen = f.buf.Len()
	return nil
}

type noSyncWriter struct{ bytes.Buffer }

var _ = Describe("JSONSink as an ActionGate", func() {
	var (
		file  *faultyFile
		clock time.Time
		sink  *audit.JSONSink
		tx    rules.Violation
		ctx   = context.Background()

		transitions []bool
	)
	intent := func(seq uint64) rules.ViolationEvent {
		return rules.ViolationEvent{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Kind: rules.EventIntent, Seq: seq, Message: "intent to terminate"}
	}

	BeforeEach(func() {
		logCapture()
		file = &faultyFile{}
		clock = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
		transitions = nil
		sink = audit.NewJSONSink(file,
			audit.WithClock(func() time.Time { return clock }),
			audit.WithProbeInterval(5*time.Second),
			audit.WithHealthObserver(func(healthy bool, _ error) { transitions = append(transitions, healthy) }),
		)
		tx = rules.Violation{
			RuleName: "kill", ResourceType: rules.ResourceTransaction, Target: client.BackendTarget(client.BackendID{PID: 42}), ActionName: "terminate",
			TransactionSnap: &client.Transaction{
				ResourceBase: client.ResourceBase{PID: 42, User: "u", App: "a", Database: "d", State: "idle in transaction", BackendStart: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
				XactStart:    time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC),
				QueryText:    "SELECT 1",
			},
		}
	})

	It("writes and fsyncs an intent record before authorizing", func() {
		Expect(sink.Authorize(ctx, tx, intent(9))).To(Succeed())

		Expect(file.syncs).To(Equal(1))
		Expect(file.syncedLen).To(Equal(file.buf.Len()), "the whole record is durable when Authorize returns")
		recs := decode(&file.buf)
		Expect(recs).To(HaveLen(1))
		Expect(recs[0]).To(HaveKeyWithValue("kind", "intent"))
		Expect(recs[0]).To(HaveKeyWithValue("seq", float64(9)))
		Expect(recs[0]).To(HaveKeyWithValue("rule", "kill"))
		Expect(recs[0]).To(HaveKeyWithValue("action", "terminate"))
		Expect(recs[0]).To(HaveKeyWithValue("pid", float64(42)))
		Expect(recs[0]).To(HaveKeyWithValue("backend_start", "2026-01-01T00:00:00Z"))
		Expect(recs[0]).To(HaveKeyWithValue("xact_start", "2026-01-02T03:00:00Z"))
		Expect(recs[0]).To(HaveKey("violation_id"))
		Expect(sink.Healthy()).To(Succeed())
	})

	It("leaves the target-pinning fields off every other record kind", func() {
		sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventSent, Seq: 10})
		Expect(decode(&file.buf)[0]).NotTo(HaveKey("backend_start"))
		Expect(decode(&file.buf)[0]).NotTo(HaveKey("xact_start"))
	})

	It("refuses when the write fails and does not report the action as authorized", func() {
		file.writeErr = errors.New("no space left on device")
		err := sink.Authorize(ctx, tx, intent(1))
		Expect(err).To(MatchError(audit.ErrUnhealthy))
		Expect(err).To(MatchError(ContainSubstring("no space left")))
		Expect(sink.Healthy()).To(MatchError(ContainSubstring("no space left")))
		Expect(transitions).To(Equal([]bool{false}))
	})

	It("refuses when only the fsync fails", func() {
		file.syncErr = errors.New("input/output error")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(MatchError(ContainSubstring("input/output error")))
		Expect(sink.Healthy()).To(HaveOccurred())
	})

	It("keeps a failed fsync against the sink until a later fsync succeeds", func() {
		file.syncErr = errors.New("eio")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(HaveOccurred())

		// Unsynced event writes reach the page cache and prove nothing.
		sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventDetected})
		Expect(sink.Healthy()).To(MatchError(ContainSubstring("eio")))

		file.syncErr = nil
		sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventSent})
		Expect(sink.Healthy()).To(Succeed(), "a synced event write is proof enough")
	})

	It("refuses when the writer cannot fsync at all", func() {
		w := &noSyncWriter{}
		s := audit.NewJSONSink(w)
		Expect(s.Authorize(ctx, tx, intent(1))).To(MatchError(audit.ErrUnhealthy))
		Expect(w.Len()).To(BeZero())
	})

	It("fails fast while unhealthy, probing at most once per interval", func() {
		file.writeErr = errors.New("disk full")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(HaveOccurred())
		Expect(file.writes).To(Equal(1))

		for range 20 {
			Expect(sink.Authorize(ctx, tx, intent(2))).To(MatchError(audit.ErrUnhealthy))
		}
		Expect(file.writes).To(Equal(1), "no writer calls between probes")

		clock = clock.Add(5 * time.Second)
		Expect(sink.Authorize(ctx, tx, intent(3))).To(HaveOccurred())
		Expect(file.writes).To(Equal(2), "one probe once the interval has elapsed")
		Expect(sink.Authorize(ctx, tx, intent(4))).To(HaveOccurred())
		Expect(file.writes).To(Equal(2))
	})

	It("recovers on the first successful probe and authorizes that action", func() {
		file.writeErr = errors.New("disk full")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(HaveOccurred())

		file.writeErr = nil
		Expect(sink.Authorize(ctx, tx, intent(2))).To(HaveOccurred(), "still inside the probe interval")
		clock = clock.Add(6 * time.Second)
		Expect(sink.Authorize(ctx, tx, intent(3))).To(Succeed())

		Expect(sink.Healthy()).To(Succeed())
		Expect(transitions).To(Equal([]bool{false, true}))
		Expect(decode(&file.buf)).To(HaveLen(1))
		// And the next action needs no probe wait.
		Expect(sink.Authorize(ctx, tx, intent(4))).To(Succeed())
	})

	It("recovers from an fsync failure", func() {
		file.syncErr = errors.New("eio")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(HaveOccurred())
		file.syncErr = nil
		clock = clock.Add(time.Minute)
		Expect(sink.Authorize(ctx, tx, intent(2))).To(Succeed())
		Expect(transitions).To(Equal([]bool{false, true}))
	})

	It("is made unhealthy by a failing ordinary event and healed by a successful one", func() {
		file.writeErr = errors.New("disk full")
		sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventDetected})
		Expect(sink.Healthy()).To(HaveOccurred())
		file.writeErr = nil
		sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventDetected})
		Expect(sink.Healthy()).To(Succeed())
		Expect(transitions).To(Equal([]bool{false, true}))
	})

	It("notifies once per transition, not per failed write", func() {
		file.writeErr = errors.New("disk full")
		for range 5 {
			sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventDetected})
		}
		Expect(transitions).To(Equal([]bool{false}))
	})

	It("terminates a partial line left by a failed write before the next record", func() {
		file.writeErr = errors.New("disk full")
		Expect(sink.Authorize(ctx, tx, intent(1))).To(HaveOccurred())
		file.writeErr = nil
		clock = clock.Add(time.Minute)
		Expect(sink.Authorize(ctx, tx, intent(2))).To(Succeed())
		Expect(file.buf.String()).To(HavePrefix("\n"))
		Expect(decode(&file.buf)).To(HaveLen(1))
	})

	Describe("ObserveReopen", func() {
		It("makes the sink unhealthy on failure, regardless of later successful writes", func() {
			sink.ObserveReopen(errors.New("permission denied"))
			Expect(sink.Healthy()).To(MatchError(ContainSubstring("permission denied")))
			Expect(sink.Authorize(ctx, tx, intent(1))).To(MatchError(audit.ErrUnhealthy))
			Expect(file.writes).To(BeZero(), "a stale descriptor is never trusted for an intent")

			sink.ViolationEvent(tx, rules.ViolationEvent{Kind: rules.EventDetected})
			Expect(sink.Healthy()).To(HaveOccurred(), "a write to the stale file does not clear it")
			Expect(transitions).To(Equal([]bool{false}))
		})

		It("recovers on a later successful reopen", func() {
			sink.ObserveReopen(errors.New("permission denied"))
			sink.ObserveReopen(nil)
			Expect(sink.Healthy()).To(Succeed())
			Expect(sink.Authorize(ctx, tx, intent(1))).To(Succeed())
			Expect(transitions).To(Equal([]bool{false, true}))
		})
	})
})
