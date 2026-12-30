package client

// This file is the only place tusk sends pg_cancel_backend or
// pg_terminate_backend, and signalRow is the only function that does. The SQL
// is local to signalRow (no package-level identifier holds it, so nothing else
// in the package can reuse it), and signalRow calls allowSignal before it
// touches the pool. signal_guard_test.go checks this on the AST and says what
// it cannot catch.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// There is deliberately no way to signal a bare PID: Postgres reuses PIDs, and
// a pooled backend runs a different statement every few milliseconds, so a PID
// names whatever happens to live there when the signal lands. Every exported
// signaling method takes a Target, which the signal statement verifies; a spec
// fails if one that does not is added.

// sqlInsufficientPrivilege is SQLSTATE 42501: pg_cancel_backend and
// pg_terminate_backend raise it for a session the role may not signal.
const sqlInsufficientPrivilege = "42501"

// IsInsufficientPrivilege reports whether err is Postgres refusing the signal
// for lack of privilege (pg_signal_backend, or membership in the target's
// role). It goes by SQLSTATE, never by message text, which is localized.
func IsInsufficientPrivilege(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == sqlInsufficientPrivilege
}

// ErrReadOnly is returned, with nothing sent to the server, by every method
// that would cancel a query or terminate a backend on a DB created with
// WithReadOnly.
var ErrReadOnly = errors.New("read-only: cancel and terminate are disabled")

// allowSignal is the single enforcement point for read-only profiles.
//
// It is deliberately a client-side check. PostgreSQL offers no session setting
// that blocks signaling: default_transaction_read_only, SET TRANSACTION READ
// ONLY and the like only restrict writes, and pg_cancel_backend /
// pg_terminate_backend run happily inside a read-only transaction. A server-side
// guarantee needs a role without pg_signal_backend (and not a superuser).
func (d *DB) allowSignal() error {
	if d.readOnly {
		return ErrReadOnly
	}
	return nil
}

type signalOp int

const (
	opCancel signalOp = iota
	opTerminate
)

// signalRow is the one place that sends a signal. It checks allowSignal first,
// then runs the signal against t, whose identity and guards are verified in the
// same statement. There is no bare-PID form. It returns the name
// of the function it called, for messages, and the row to Scan.
//
// By target, the identity check, the guard check and the signal are one
// statement, so a reused PID, or a newer transaction or query on the same
// backend, is never signaled: no row matches unless every scoped column is
// equal. A NULL column matches nothing. The guards are evaluated against the
// same pg_stat_activity row and pg_roles snapshot as the signal, and a hidden
// backend_type or usesysid counts as a refusal. CASE evaluates the signal only
// when no guard refused. refused is NULL when the signal was sent.
func (d *DB) signalRow(ctx context.Context, op signalOp, t *Target) (string, pgx.Row, error) {
	if err := d.allowSignal(); err != nil {
		return "", nil, err
	}
	fn := "pg_cancel_backend"
	if op == opTerminate {
		fn = "pg_terminate_backend"
	}
	if !t.Known() {
		return fn, nil, fmt.Errorf("pid %d: %w", t.Backend.PID, ErrIdentityUnknown)
	}
	var start any // NULL unless the target is transaction or query scoped
	if t.Scope != ScopeBackend {
		start = t.Start
	}
	const byTarget = `SELECT g.refused, CASE WHEN g.refused IS NULL THEN %s(g.pid) END
FROM (
  SELECT a.pid,
    CASE
      WHEN $5::boolean AND a.backend_type IS DISTINCT FROM 'client backend' THEN 'backend_type'
      WHEN $8::text IS NOT NULL AND a.application_name IS DISTINCT FROM $8::text THEN 'app_changed'
      WHEN ($6::boolean OR $7::boolean) AND r.oid IS NULL THEN 'role_unknown'
      WHEN $6::boolean AND r.rolsuper THEN 'superuser'
      WHEN $7::boolean AND r.rolreplication THEN 'replication'
    END AS refused
  FROM pg_stat_activity a
  LEFT JOIN pg_roles r ON r.oid = a.usesysid
  WHERE a.pid = $1 AND a.backend_start = $2
    AND ($3::text <> 'transaction' OR a.xact_start = $4::timestamptz)
    AND ($3::text <> 'query' OR a.query_start = $4::timestamptz)
) g`
	return fn, d.pool.QueryRow(ctx, fmt.Sprintf(byTarget, fn), t.Backend.PID, t.Backend.BackendStart,
		string(t.Scope), start, t.Guard.ClientBackendOnly, t.Guard.NotSuperuser, t.Guard.NotReplication, t.Guard.ExpectApp), nil
}

// CancelQueryByID cancels the current query of the target, which must match
// exactly. It returns ErrBackendGone, without signaling anything, if no live
// backend matches, and ErrIdentityUnknown if the target cannot be verified.
func (d *DB) CancelQueryByID(ctx context.Context, t Target) error {
	return d.signalByTarget(ctx, opCancel, t)
}

// TerminateBackendByID terminates the target backend, with the same
// guarantees as CancelQueryByID.
func (d *DB) TerminateBackendByID(ctx context.Context, t Target) error {
	return d.signalByTarget(ctx, opTerminate, t)
}

func (d *DB) signalByTarget(ctx context.Context, op signalOp, t Target) error {
	fn, row, err := d.signalRow(ctx, op, &t)
	if err != nil {
		return err
	}
	var (
		refused *string
		ok      *bool
	)
	err = row.Scan(&refused, &ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("pid %d (started %s): %w", t.Backend.PID, t.Backend.BackendStart.Format(time.RFC3339Nano), ErrBackendGone)
	}
	if err != nil {
		action := "terminate"
		if op == opCancel {
			action = "cancel query for"
		}
		// A missing privilege (42501) becomes an actionable message.
		return signalError(action, t.Backend.PID, err)
	}
	if refused != nil {
		return &GuardedError{PID: t.Backend.PID, Reason: *refused}
	}
	if ok == nil || !*ok {
		return fmt.Errorf("%s(%d) returned false", fn, t.Backend.PID)
	}
	return nil
}
