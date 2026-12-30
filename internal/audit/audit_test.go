package audit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func decode(buf *bytes.Buffer) []map[string]any {
	GinkgoHelper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		m := map[string]any{}
		Expect(json.Unmarshal([]byte(line), &m)).To(Succeed(), line)
		out = append(out, m)
	}
	return out
}

// flakyWriter accepts at most limit bytes per Write while failing (a short
// write plus an error), and behaves normally when ok is set. It records what
// reached the "file", including partial writes.
type flakyWriter struct {
	buf     bytes.Buffer
	failing bool
	limit   int
	calls   int
	syncs   int
}

func (f *flakyWriter) Write(p []byte) (int, error) {
	f.calls++
	if !f.failing {
		return f.buf.Write(p)
	}
	n := min(f.limit, len(p))
	f.buf.Write(p[:n])
	return n, errors.New("disk full")
}

func (f *flakyWriter) Sync() error { f.syncs++; return nil }

// logCapture swaps slog's default logger for one writing to a buffer.
func logCapture() *bytes.Buffer {
	var b bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	DeferCleanup(func() { slog.SetDefault(old) })
	return &b
}

var _ = Describe("JSONSink", func() {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

	It("writes the documented fields for a query violation", func() {
		var buf bytes.Buffer
		s := audit.NewJSONSink(&buf)
		v := rules.Violation{
			RuleName: "slow", ResourceType: rules.ResourceQuery, Target: client.BackendTarget(client.BackendID{PID: 42}), ActionName: "cancel", DryRun: true,
			QuerySnap: &client.Query{
				ResourceBase: client.ResourceBase{PID: 42, User: "u", App: "a", Database: "d", ClientAddr: "10.0.0.1", State: "active"},
				QueryText:    "SELECT 1",
			},
		}
		s.ViolationEvent(v, rules.ViolationEvent{Time: at, Kind: rules.EventAction, Message: "m", Seq: 7})

		recs := decode(&buf)
		Expect(recs).To(HaveLen(1))
		Expect(recs[0]).To(Equal(map[string]any{
			"time": "2026-01-02T03:04:05.000000006Z", "seq": float64(7), "violation_id": float64(0), "kind": "action", "message": "m",
			"rule": "slow", "resource": "query", "pid": float64(42), "action": "cancel", "dry_run": true,
			"user": "u", "app": "a", "database": "d", "client_addr": "10.0.0.1", "state": "active",
			"query": "SELECT 1",
		}))
	})

	It("includes blocking_pid for locks and context for transactions", func() {
		var buf bytes.Buffer
		s := audit.NewJSONSink(&buf)
		s.ViolationEvent(rules.Violation{
			RuleName: "l", ResourceType: rules.ResourceLock, Target: client.BackendTarget(client.BackendID{PID: 7}), ActionName: "log",
			LockSnap: &client.Lock{BlockedPID: 7, BlockingPID: 9, BlockedUser: "bu", BlockedQuery: "UPDATE t"},
		}, rules.ViolationEvent{Time: at, Kind: rules.EventDetected})
		s.ViolationEvent(rules.Violation{
			RuleName: "t", ResourceType: rules.ResourceTransaction, Target: client.BackendTarget(client.BackendID{PID: 8}), ActionName: "terminate",
			TransactionSnap: &client.Transaction{ResourceBase: client.ResourceBase{User: "tu", State: "idle in transaction"}, QueryText: "BEGIN"},
		}, rules.ViolationEvent{Time: at, Kind: rules.EventClosed})

		recs := decode(&buf)
		Expect(recs[0]).To(HaveKeyWithValue("blocking_pid", float64(9)))
		Expect(recs[0]).To(HaveKeyWithValue("user", "bu"))
		Expect(recs[0]).To(HaveKeyWithValue("kind", "detected"))
		Expect(recs[1]).To(HaveKeyWithValue("state", "idle in transaction"))
		Expect(recs[1]).To(HaveKeyWithValue("kind", "closed"))
		Expect(recs[1]).NotTo(HaveKey("blocking_pid"))
	})

	It("truncates long queries on a rune boundary", func() {
		var buf bytes.Buffer
		s := audit.NewJSONSink(&buf)
		long := strings.Repeat("é", audit.MaxQueryRunes+10) // 2 bytes per rune
		s.ViolationEvent(rules.Violation{QuerySnap: &client.Query{QueryText: long}}, rules.ViolationEvent{Time: at})

		q := decode(&buf)[0]["query"].(string)
		Expect(utf8.ValidString(q)).To(BeTrue())
		Expect(utf8.RuneCountInString(q)).To(Equal(audit.MaxQueryRunes))
	})

	It("emits one intact line per event under concurrent use", func() {
		var buf bytes.Buffer
		s := audit.NewJSONSink(&buf)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					s.ViolationEvent(rules.Violation{RuleName: "r"}, rules.ViolationEvent{Time: at, Kind: rules.EventSent})
				}
			}()
		}
		wg.Wait()
		Expect(decode(&buf)).To(HaveLen(400))
	})

	It("confines a short write to one line and recovers", func() {
		logs := logCapture()
		w := &flakyWriter{failing: true, limit: 10}
		s := audit.NewJSONSink(w)
		ev := func(k rules.EventKind) {
			s.ViolationEvent(rules.Violation{RuleName: "r"}, rules.ViolationEvent{Time: at, Kind: k})
		}

		ev(rules.EventDetected) // short write: partial line, no newline
		ev(rules.EventAction)   // fails again
		w.failing = false
		ev(rules.EventCooldown)
		ev(rules.EventClosed)

		var good []string
		for _, line := range strings.Split(w.buf.String(), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil {
				good = append(good, m["kind"].(string))
			}
		}
		Expect(good).To(Equal([]string{"cooldown", "closed"}))
		Expect(logs.String()).To(ContainSubstring("audit recovered"))
		Expect(logs.String()).To(ContainSubstring("lost=2"))
		Expect(strings.Count(logs.String(), "audit recovered")).To(Equal(1))
	})

	It("rate-limits repeated failure logs and logs again after the interval", func() {
		logs := logCapture()
		w := &flakyWriter{failing: true}
		s := audit.NewJSONSink(w)
		now := at
		s.SetNow(func() time.Time { return now })
		ev := func() { s.ViolationEvent(rules.Violation{}, rules.ViolationEvent{Time: at}) }

		for range 5 {
			ev()
			now = now.Add(time.Second)
		}
		Expect(strings.Count(logs.String(), "write failed")).To(Equal(1))

		now = now.Add(time.Minute)
		ev()
		Expect(strings.Count(logs.String(), "write failed")).To(Equal(2))
		Expect(w.calls).To(Equal(6))
	})

	It("syncs after sent, error and closed events only", func() {
		w := &flakyWriter{}
		s := audit.NewJSONSink(w)
		for _, k := range []rules.EventKind{rules.EventDetected, rules.EventAction, rules.EventCooldown} {
			s.ViolationEvent(rules.Violation{}, rules.ViolationEvent{Time: at, Kind: k})
		}
		Expect(w.syncs).To(Equal(0))
		for _, k := range []rules.EventKind{rules.EventSent, rules.EventError, rules.EventClosed} {
			s.ViolationEvent(rules.Violation{}, rules.ViolationEvent{Time: at, Kind: k})
		}
		Expect(w.syncs).To(Equal(3))
	})

	It("reports dry_run as suppression: manual events are never dry_run", func() {
		var buf bytes.Buffer
		s := audit.NewJSONSink(&buf)
		v := rules.Violation{RuleName: "r", DryRun: true}
		s.ViolationEvent(v, rules.ViolationEvent{Time: at, Kind: rules.EventAction})
		s.ViolationEvent(v, rules.ViolationEvent{Time: at, Kind: rules.EventSent, Manual: true})

		recs := decode(&buf)
		Expect(recs[0]).To(HaveKeyWithValue("dry_run", true))
		Expect(recs[0]).NotTo(HaveKey("manual"))
		Expect(recs[1]).To(HaveKeyWithValue("dry_run", false))
		Expect(recs[1]).To(HaveKeyWithValue("manual", true))
	})

	It("receives every event of a real engine run", func() {
		var buf bytes.Buffer
		engine := rules.NewEngine(nil, nil, rules.WithRetention(time.Minute, 10))
		built, err := rules.BuildRules([]rules.RuleConfig{{Name: "r", Resource: "query", When: "true", Action: "log"}}, false)
		Expect(err).NotTo(HaveOccurred())
		engine.UpdateRules(built)
		engine.SetEventSink(audit.NewJSONSink(&buf))

		engine.Evaluate(context.Background(), rules.Snapshot{Queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 3}}}})
		engine.Evaluate(context.Background(), rules.Snapshot{})

		kinds := make([]any, 0, 4)
		for _, r := range decode(&buf) {
			kinds = append(kinds, r["kind"])
		}
		Expect(kinds).To(Equal([]any{"detected", "action", "sent", "closed"}))

		recs := decode(&buf)
		for i, r := range recs {
			Expect(r["seq"]).To(Equal(float64(i + 1)))
			Expect(r["violation_id"]).To(Equal(recs[0]["violation_id"]))
		}
		Expect(recs[0]["violation_id"]).NotTo(BeZero())
	})
})

var _ = Describe("FileSink", func() {
	It("creates the file 0600, reopens after rotation and closes", func() {
		path := filepath.Join(GinkgoT().TempDir(), "audit.jsonl")
		f, err := audit.OpenFile(path)
		Expect(err).NotTo(HaveOccurred())
		_, err = f.Write([]byte("one\n"))
		Expect(err).NotTo(HaveOccurred())

		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))

		Expect(os.Rename(path, path+".1")).To(Succeed())
		Expect(f.Reopen()).To(Succeed())
		_, err = f.Write([]byte("two\n"))
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Close()).To(Succeed())

		Expect(os.ReadFile(path + ".1")).To(Equal([]byte("one\n"))) //nolint:gosec // test-controlled path
		Expect(os.ReadFile(path)).To(Equal([]byte("two\n")))        //nolint:gosec // test-controlled path
	})

	It("appends to an existing file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "audit.jsonl")
		Expect(os.WriteFile(path, []byte("old\n"), 0o600)).To(Succeed())
		f, err := audit.OpenFile(path)
		Expect(err).NotTo(HaveOccurred())
		_, _ = f.Write([]byte("new\n"))
		Expect(f.Close()).To(Succeed())
		Expect(os.ReadFile(path)).To(Equal([]byte("old\nnew\n"))) //nolint:gosec // test-controlled path
	})
})
