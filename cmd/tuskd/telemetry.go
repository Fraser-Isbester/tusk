package main

import (
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/metrics"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// resource label values for fetch metrics; a fixed enum keeps cardinality bounded.
const (
	resQueries      = "queries"
	resTransactions = "transactions"
	resLocks        = "locks"
)

// tickResult is the outcome of one evaluation tick.
type tickResult struct {
	Duration time.Duration // fetch + evaluate

	QueriesErr, TransactionsErr, LocksErr error
	Queries, Transactions, Locks          int // rows fetched (0 for a failed fetch)
}

// failed lists the resources whose fetch failed.
func (t tickResult) failed() []string {
	var f []string
	if t.QueriesErr != nil {
		f = append(f, resQueries)
	}
	if t.TransactionsErr != nil {
		f = append(f, resTransactions)
	}
	if t.LocksErr != nil {
		f = append(f, resLocks)
	}
	return f
}

// tickObserver is told about every completed evaluation tick.
type tickObserver interface{ ObserveTick(tickResult) }

// reloadObserver is told about every config reload attempt. current is the
// rule set in effect afterwards (the old one when the reload failed).
type reloadObserver interface {
	ObserveReload(err error, current []rules.Rule)
}

// health tracks whether the daemon can currently see the database. It backs
// /readyz: alive-but-blind must be distinguishable from healthy.
type health struct {
	clock    func() time.Time
	interval time.Duration

	mu          sync.Mutex
	seen        bool
	lastFailed  []string     // resources that failed on the last tick
	lastSuccess time.Time    // completion time of the last fully successful tick
	auditErr    func() error // non-nil with --audit-required: reports the audit log's health
}

func (h *health) ObserveTick(t tickResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = true
	h.lastFailed = t.failed()
	if len(h.lastFailed) == 0 {
		h.lastSuccess = h.clock()
	}
}

// Ready returns nil when the last tick fetched everything and finished within
// max(3*interval, 10s), otherwise an error holding a one-line reason. The
// age check catches a loop wedged inside a fetch, where no tick ever
// completes to report a failure.
func (h *health) Ready() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.auditErr != nil {
		if err := h.auditErr(); err != nil {
			return fmt.Errorf("audit log unhealthy, actions are blocked: %w", err)
		}
	}
	if !h.seen {
		return errors.New("no evaluation has completed yet")
	}
	if len(h.lastFailed) > 0 {
		return fmt.Errorf("last evaluation failed to fetch: %s", strings.Join(h.lastFailed, ", "))
	}
	limit := max(3*h.interval, 10*time.Second)
	if age := h.clock().Sub(h.lastSuccess); age > limit {
		return fmt.Errorf("last successful evaluation was %s ago (limit %s)", age.Round(time.Second), limit)
	}
	return nil
}

// telemetry owns the daemon's metrics and implements every observer hook, so
// the engine, loop and reloader stay unaware of Prometheus. It is also a
// rules.EventSink.
type telemetry struct {
	reg    *metrics.Registry
	health *health
	clock  func() time.Time

	evaluations   metrics.Counter
	evalDuration  metrics.Histogram
	lastEval      metrics.Gauge
	lastEvalOK    metrics.Gauge
	fetchErrors   *metrics.CounterVec
	snapshotRows  *metrics.GaugeVec
	detected      *metrics.CounterVec
	active        *metrics.GaugeVec
	actions       *metrics.CounterVec
	rulesGauge    *metrics.GaugeVec
	reloads       *metrics.CounterVec
	reloadSuccess metrics.Gauge
	auditErrors   metrics.Counter
	auditHealthy  metrics.Gauge
	auditRequired bool
	notifications *metrics.CounterVec
	notifyQueue   *metrics.GaugeVec
}

var (
	_ rules.EventSink = (*telemetry)(nil)
	_ tickObserver    = (*telemetry)(nil)
	_ reloadObserver  = (*telemetry)(nil)
	_ notify.Observer = (*telemetry)(nil)
)

// evalBuckets suit a loop that normally takes milliseconds to a few seconds.
var evalBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

func newTelemetry(clock func() time.Time, interval time.Duration) *telemetry {
	reg := metrics.NewRegistry()
	t := &telemetry{
		reg:    reg,
		clock:  clock,
		health: &health{clock: clock, interval: interval},
	}

	version, commit := buildInfo()
	reg.NewGaugeVec("tuskd_build_info", "Build information; the value is always 1.", "version", "commit").
		With(version, commit).Set(1)

	t.evaluations = reg.NewCounter("tuskd_evaluations_total", "Evaluation ticks completed, including ticks with failed fetches.")
	t.evalDuration = reg.NewHistogram("tuskd_evaluation_duration_seconds", "Time to fetch a snapshot and evaluate all rules.", evalBuckets)
	t.lastEval = reg.NewGauge("tuskd_last_evaluation_timestamp_seconds", "Unix time the last evaluation tick completed.")
	t.lastEvalOK = reg.NewGauge("tuskd_last_successful_evaluation_timestamp_seconds", "Unix time the last evaluation tick completed with all fetches succeeding.")
	t.fetchErrors = reg.NewCounterVec("tuskd_fetch_errors_total", "Failed snapshot fetches by resource.", "resource")
	t.snapshotRows = reg.NewGaugeVec("tuskd_snapshot_resources", "Rows seen by the last successful fetch of each resource.", "resource")
	t.detected = reg.NewCounterVec("tuskd_violations_detected_total", "Violations detected, by rule and resource type.", "rule", "resource")
	t.active = reg.NewGaugeVec("tuskd_violations_active", "Violations currently open, by rule.", "rule")
	t.actions = reg.NewCounterVec("tuskd_actions_total", "Actions by rule, action and result: executed, failed, dry_run (suppressed by dry-run), or blocked_audit (refused because --audit-required could not record the intent; counted per attempt).", "rule", "action", "result")
	t.rulesGauge = reg.NewGaugeVec("tuskd_rules", "Configured rules by state.", "state")
	t.reloads = reg.NewCounterVec("tuskd_config_reloads_total", "Config reload attempts on SIGHUP, by result.", "result")
	t.reloadSuccess = reg.NewGauge("tuskd_config_last_reload_success_timestamp_seconds", "Unix time the configuration was last loaded successfully (startup counts).")
	t.auditErrors = reg.NewCounter("tuskd_audit_write_errors_total", "Failed audit writes and syncs; each failed write is a lost audit event.")

	t.auditHealthy = reg.NewGauge("tuskd_audit_healthy", "1 while the last audit write and fsync succeeded, 0 while the audit log is failing.")
	t.auditHealthy.Set(1)

	t.notifications = reg.NewCounterVec("tuskd_notifications_total", "Notifications by notifier and result: delivered, failed (after retries), dropped (queue overflow or lost at shutdown), or suppressed (dedupe or min_interval).", "notifier", "result")
	t.notifyQueue = reg.NewGaugeVec("tuskd_notification_queue_length", "Notifications waiting for delivery, by notifier.", "notifier")

	// Export zeroes up front so rate() and increase() see the first event.
	for _, r := range []string{resQueries, resTransactions, resLocks} {
		t.fetchErrors.With(r)
		t.snapshotRows.With(r)
	}
	t.reloads.With("success")
	t.reloads.With("failure")
	return t
}

// buildInfo reads version and VCS revision from the Go build info, which is
// populated for `go install` and `go build` inside a git checkout.
func buildInfo() (version, commit string) {
	version, commit = "unknown", "unknown"
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	if v := bi.Main.Version; v != "" {
		version = v
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			commit = s.Value
			if len(commit) > 12 {
				commit = commit[:12]
			}
		}
	}
	return
}

// ObserveTick implements tickObserver.
func (t *telemetry) ObserveTick(r tickResult) {
	now := float64(t.clock().UnixNano()) / 1e9
	t.evaluations.Inc()
	t.evalDuration.Observe(r.Duration.Seconds())
	t.lastEval.Set(now)

	// A failed fetch leaves the previous row count: zero would be a lie, and
	// the fetch error counter already tells the story.
	for _, f := range []struct {
		name string
		err  error
		rows int
	}{
		{resQueries, r.QueriesErr, r.Queries},
		{resTransactions, r.TransactionsErr, r.Transactions},
		{resLocks, r.LocksErr, r.Locks},
	} {
		if f.err != nil {
			t.fetchErrors.With(f.name).Inc()
		} else {
			t.snapshotRows.With(f.name).Set(float64(f.rows))
		}
	}
	if len(r.failed()) == 0 {
		t.lastEvalOK.Set(now)
	}
	t.health.ObserveTick(r)
}

// ViolationEvent implements rules.EventSink.
//
// Action results are derived from the event kinds the engine emits:
//   - an automatic action on a dry-run rule emits "action" and never "sent"
//     or "error", so the "action" event of a dry-run violation is the one
//     dry_run count;
//   - every executed action, automatic or manual, ends in exactly one "sent"
//     (executed) or "error" (failed), while its preceding "action" event is
//     not counted on its own;
//   - manual actions on dry-run rules really execute, so they are not dry runs.
//
// The engine has no event for an action suppressed by cooldown, so there is
// no "skipped" result.
func (t *telemetry) ViolationEvent(v rules.Violation, e rules.ViolationEvent) {
	switch e.Kind {
	case rules.EventDetected:
		t.detected.With(v.RuleName, string(v.ResourceType)).Inc()
		t.active.With(v.RuleName).Inc()
	case rules.EventClosed: // includes closes caused by eviction at the violation cap
		t.active.With(v.RuleName).Dec()
	case rules.EventAction:
		if v.DryRun && !e.Manual {
			t.actions.With(v.RuleName, v.ActionName, "dry_run").Inc()
		}
	case rules.EventSent:
		t.actions.With(v.RuleName, v.ActionName, "executed").Inc()
	case rules.EventError:
		t.actions.With(v.RuleName, v.ActionName, "failed").Inc()
	}
}

// SetRules refreshes the rules gauge and pre-creates per-rule series at zero.
//
// Series of rules removed by a reload keep being exported until restart:
// counters must not vanish mid-flight (increase() over a window that spans
// the reload would lose data), and violations of a removed rule can still
// close afterwards and must be able to bring tuskd_violations_active back to
// zero. Cardinality stays bounded by the rule names ever configured.
func (t *telemetry) SetRules(rs []rules.Rule) {
	var enabled, disabled float64
	for _, r := range rs {
		if r.Enabled {
			enabled++
		} else {
			disabled++
		}
		t.active.With(r.Name)
		t.detected.With(r.Name, string(r.Resource))
		if r.DryRun {
			t.actions.With(r.Name, r.Action.Name(), "dry_run")
		} else {
			t.actions.With(r.Name, r.Action.Name(), "executed")
			t.actions.With(r.Name, r.Action.Name(), "failed")
			if t.auditRequired && r.Action.Name() != "log" {
				t.actions.With(r.Name, r.Action.Name(), resultBlockedAudit)
			}
		}
	}
	t.rulesGauge.With("enabled").Set(enabled)
	t.rulesGauge.With("disabled").Set(disabled)
}

// RequireAudit makes /readyz fail while healthy returns an error, and exports
// the blocked_audit series of every gated rule. Call it before SetRules.
func (t *telemetry) RequireAudit(healthy func() error) {
	t.health.mu.Lock()
	t.health.auditErr = healthy
	t.health.mu.Unlock()
	t.auditRequired = true
}

// ObserveAuditHealth is the audit sink's health observer.
func (t *telemetry) ObserveAuditHealth(healthy bool, _ error) {
	if healthy {
		t.auditHealthy.Set(1)
	} else {
		t.auditHealthy.Set(0)
	}
}

// MarkConfigLoaded records a successful initial config load.
func (t *telemetry) MarkConfigLoaded() {
	t.reloadSuccess.Set(float64(t.clock().UnixNano()) / 1e9)
}

// ObserveReload implements reloadObserver.
func (t *telemetry) ObserveReload(err error, current []rules.Rule) {
	if err != nil {
		t.reloads.With("failure").Inc()
		return
	}
	t.reloads.With("success").Inc()
	t.MarkConfigLoaded()
	t.SetRules(current)
}

// Added implements notify.Observer.
func (t *telemetry) Added(notifier string) {
	for _, r := range []string{notify.ResultDelivered, notify.ResultFailed, notify.ResultDropped, notify.ResultSuppressed} {
		t.notifications.With(notifier, r)
	}
}

// Count implements notify.Observer.
func (t *telemetry) Count(notifier, result string) { t.notifications.With(notifier, result).Inc() }

// QueueLength implements notify.Observer.
func (t *telemetry) QueueLength(notifier string, n int) {
	t.notifyQueue.With(notifier).Set(float64(n))
}

// countAuditErrors wraps the audit destination and counts failed writes and
// syncs. It exposes Sync only when w has it, because the audit sink fsyncs
// exactly when its writer offers Sync.
func (t *telemetry) countAuditErrors(w io.Writer) io.Writer {
	cw := &countingWriter{w: w, errs: t.auditErrors}
	if s, ok := w.(interface{ Sync() error }); ok {
		return &countingSyncWriter{countingWriter: cw, s: s}
	}
	return cw
}

type countingWriter struct {
	w    io.Writer
	errs metrics.Counter
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		c.errs.Inc()
	}
	return n, err
}

type countingSyncWriter struct {
	*countingWriter
	s interface{ Sync() error }
}

func (c *countingSyncWriter) Sync() error {
	err := c.s.Sync()
	if err != nil {
		c.errs.Inc()
	}
	return err
}
