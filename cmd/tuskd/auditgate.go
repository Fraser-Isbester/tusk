package main

import (
	"context"
	"errors"
	"io"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// resultBlockedAudit is the tuskd_actions_total result for an action the audit
// gate refused because its intent could not be durably recorded.
const resultBlockedAudit = "blocked_audit"

// validateAuditFlags rejects --audit-required without a file to be durable in.
func validateAuditFlags(required bool, path string) error {
	if required && path == "-" {
		return errors.New("--audit-required needs --audit-file: stdout cannot be fsynced, so records written there are not durable")
	}
	return nil
}

// auditWiring is the audit sink with everything tuskd hangs off it.
type auditWiring struct {
	sink *audit.JSONSink
	// gate is non-nil only with --audit-required.
	gate rules.ActionGate
	// reopen reopens the audit file and reports the outcome to the sink; nil
	// when there is nothing to reopen.
	reopen func() error
}

// wireAudit builds the audit sink over out, hooking it into telemetry. With
// required set, the sink also gates actions, and /readyz reports not-ready
// while it is unhealthy.
func wireAudit(tel *telemetry, out io.Writer, reopen func() error, required bool, opts ...audit.Option) auditWiring {
	opts = append([]audit.Option{audit.WithHealthObserver(tel.ObserveAuditHealth)}, opts...)
	w := auditWiring{sink: audit.NewJSONSink(tel.countAuditErrors(out), opts...)}
	w.reopen = reopen
	if reopen != nil {
		w.reopen = func() error {
			err := reopen()
			w.sink.ObserveReopen(err)
			return err
		}
	}
	if required {
		tel.RequireAudit(w.sink.Healthy)
		w.gate = &countingGate{next: w.sink, tel: tel}
	}
	return w
}

// countingGate counts every action its wrapped gate refuses. The count is per
// attempt (each tick retries), unlike the skipped event the engine records
// once per streak.
type countingGate struct {
	next rules.ActionGate
	tel  *telemetry
}

func (g *countingGate) Authorize(ctx context.Context, v rules.Violation, intent rules.ViolationEvent) error {
	err := g.next.Authorize(ctx, v, intent)
	if err != nil {
		g.tel.actions.With(v.RuleName, v.ActionName, resultBlockedAudit).Inc()
	}
	return err
}
