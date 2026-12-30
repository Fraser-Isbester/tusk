package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// faultyAudit is an audit destination whose writes and fsyncs can be made to
// fail on demand.
type faultyAudit struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	writeErr error
	syncErr  error
}

func (f *faultyAudit) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.buf.Write(p)
}

func (f *faultyAudit) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncErr
}

func (f *faultyAudit) fail(err error) { f.mu.Lock(); f.writeErr = err; f.mu.Unlock() }
func (f *faultyAudit) text() string   { f.mu.Lock(); defer f.mu.Unlock(); return f.buf.String() }

// plainRoles is a rules.Directory in which every listed role is an ordinary
// one (not superuser, not replication), so the blast-radius guards allow it.
type plainRoles []string

func (p plainRoles) RoleAttributes(context.Context) ([]client.RoleAttr, error) {
	attrs := make([]client.RoleAttr, len(p))
	for i, name := range p {
		attrs[i] = client.RoleAttr{Name: name}
	}
	return attrs, nil
}

func (plainRoles) OwnBackend(int) bool { return false }

// execCounter stands in for terminate: it counts what would have been sent.
type execCounter struct {
	mu sync.Mutex
	n  int
}

func (c *execCounter) Execute(context.Context, client.Source, client.Target) error {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return nil
}
func (c *execCounter) Name() string { return "terminate" }
func (c *execCounter) count() int   { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

var _ = Describe("--audit-required", func() {
	var (
		clock *fakeClock
		tel   *telemetry
		file  *faultyAudit
		logs  *syncBuffer
		exec  *execCounter
	)

	BeforeEach(func() {
		clock = newFakeClock()
		tel = newTelemetry(clock.Now, 2*time.Second)
		file = &faultyAudit{}
		exec = &execCounter{}
		tel.ObserveTick(tickResult{}) // a completed evaluation, so only audit health can fail /readyz

		logs = &syncBuffer{}
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
		DeferCleanup(func() { slog.SetDefault(old) })
	})

	// build wires an engine the way main does: sink + gate + telemetry.
	build := func(required bool, reopen func() error) (*rules.Engine, auditWiring) {
		aw := wireAudit(tel, file, reopen, required, audit.WithClock(clock.Now), audit.WithProbeInterval(5*time.Second))
		var opts []rules.Option
		if aw.gate != nil {
			opts = append(opts, rules.WithActionGate(aw.gate))
		}
		r := mustRule("kill", "query", "true", "log")
		r.DryRun = false
		r.Action = exec
		opts = append(opts, rules.WithRetention(time.Minute, 100), rules.WithDirectory(plainRoles{"app_user"}))
		engine := rules.NewEngine([]rules.Rule{r}, nil, opts...)
		engine.SetEventSink(multiSink{aw.sink, tel})
		tel.SetRules(engine.Rules())
		return engine, aw
	}
	tick := func(engine *rules.Engine) {
		evaluate(context.Background(), engine, fetch(&fakeSource{queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 5, State: "active", BackendType: "client backend", User: "app_user"}}}}))
	}
	readyz := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		opsHandler(tel.reg.Handler(), tel.health.Ready).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return rec
	}

	Describe("flag validation", func() {
		It("requires an audit file", func() {
			err := validateAuditFlags(true, "-")
			Expect(err).To(MatchError(ContainSubstring("--audit-required needs --audit-file")))
		})
		It("accepts a file, and accepts stdout when the flag is off", func() {
			Expect(validateAuditFlags(true, "/var/log/a.jsonl")).To(Succeed())
			Expect(validateAuditFlags(false, "-")).To(Succeed())
		})
	})

	It("records an intent before every terminate while the file is healthy", func() {
		engine, _ := build(true, nil)
		tick(engine)

		Expect(exec.count()).To(Equal(1))
		text := file.text()
		Expect(text).To(ContainSubstring(`"kind":"intent"`))
		Expect(strings.Index(text, `"kind":"intent"`)).To(BeNumerically("<", strings.Index(text, `"kind":"sent"`)))
		Expect(scrape(tel)).To(sample("tuskd_audit_healthy", "1"))
		Expect(readyz().Code).To(Equal(http.StatusOK))
	})

	It("does not terminate while the audit write fails, then does after recovery", func() {
		engine, _ := build(true, nil)
		tick(engine) // healthy: acts once
		Expect(exec.count()).To(Equal(1))

		file.fail(errors.New("no space left on device"))
		tick(engine)
		tick(engine)
		Expect(exec.count()).To(Equal(1), "no action without a durable intent")

		out := scrape(tel)
		Expect(out).To(sample(`tuskd_actions_total{rule="kill",action="terminate",result="blocked_audit"}`, "2"))
		Expect(out).To(sample("tuskd_audit_healthy", "0"))
		Expect(out).To(ContainSubstring("tuskd_audit_write_errors_total"))
		Expect(out).NotTo(sample("tuskd_audit_write_errors_total", "0"))

		rec := readyz()
		Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(rec.Body.String()).To(ContainSubstring("audit log unhealthy"))
		Expect(rec.Body.String()).To(ContainSubstring("no space left"))

		file.fail(nil)
		clock.Advance(10 * time.Second)
		tick(engine)
		Expect(exec.count()).To(Equal(2))
		Expect(scrape(tel)).To(sample("tuskd_audit_healthy", "1"))
		Expect(readyz().Code).To(Equal(http.StatusOK))
	})

	It("logs each health transition once, not once per blocked action", func() {
		engine, _ := build(true, nil)
		file.fail(errors.New("disk full"))
		for range 5 {
			tick(engine)
		}
		Expect(strings.Count(logs.String(), `msg="audit log unhealthy"`)).To(Equal(1))

		file.fail(nil)
		clock.Advance(10 * time.Second)
		tick(engine)
		Expect(strings.Count(logs.String(), `msg="audit log healthy again"`)).To(Equal(1))
	})

	It("treats a failed fsync of the intent as a refusal", func() {
		engine, _ := build(true, nil)
		file.mu.Lock()
		file.syncErr = errors.New("input/output error")
		file.mu.Unlock()
		tick(engine)
		Expect(exec.count()).To(BeZero())
		Expect(readyz().Code).To(Equal(http.StatusServiceUnavailable))
	})

	It("keeps the best-effort behavior without the flag", func() {
		engine, aw := build(false, nil)
		Expect(aw.gate).To(BeNil())
		file.fail(errors.New("disk full"))
		tick(engine)
		Expect(exec.count()).To(Equal(1), "enforcement continues without a durable record")
		Expect(readyz().Code).To(Equal(http.StatusOK), "readiness ignores audit health when not required")
		Expect(scrape(tel)).To(sample("tuskd_audit_healthy", "0"))
		Expect(scrape(tel)).NotTo(ContainSubstring(`result="blocked_audit"`))
	})

	It("never gates log rules", func() {
		engine, _ := build(true, nil)
		r := mustRule("noted", "query", "true", "log")
		r.DryRun = false
		engine.UpdateRules([]rules.Rule{r})
		file.fail(errors.New("disk full"))
		tick(engine)
		vs := engine.RecentViolations()
		Expect(vs).To(HaveLen(1))
		Expect(vs[0].Events).To(ContainElement(HaveField("Kind", rules.EventSent)))
	})

	Describe("SIGHUP reopen", func() {
		It("makes a failed reopen block actions without crashing, and a later success recover", func() {
			reopenErr := errors.New("open /var/log/tuskd: no such file or directory")
			var failing = true
			engine, aw := build(true, func() error {
				if failing {
					return reopenErr
				}
				return nil
			})
			tick(engine)
			Expect(exec.count()).To(Equal(1))

			Expect(aw.reopen()).To(MatchError(reopenErr))
			tick(engine)
			Expect(exec.count()).To(Equal(1))
			Expect(readyz().Code).To(Equal(http.StatusServiceUnavailable))
			Expect(scrape(tel)).To(sample("tuskd_audit_healthy", "0"))

			failing = false
			Expect(aw.reopen()).To(Succeed())
			tick(engine)
			Expect(exec.count()).To(Equal(2))
			Expect(readyz().Code).To(Equal(http.StatusOK))
		})

		It("is reachable through the reloader", func() {
			failing := true
			_, aw := build(true, func() error {
				if failing {
					return errors.New("gone")
				}
				return nil
			})
			rl := &reloader{
				load:        func() (*config.Config, error) { return nil, errors.New("no config") },
				engine:      rules.NewEngine(nil, nil, rules.WithRetention(time.Minute, 10)),
				reopenAudit: aw.reopen,
			}
			Expect(rl.Reload()).To(HaveOccurred())
			Expect(aw.sink.Healthy()).To(HaveOccurred())
			failing = false
			Expect(rl.Reload()).To(HaveOccurred()) // config still fails; the reopen succeeded
			Expect(aw.sink.Healthy()).To(Succeed())
		})
	})
})
