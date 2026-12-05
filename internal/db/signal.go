package db

// This file is the only place tusk sends pg_cancel_backend or
// pg_terminate_backend. Every function here that reaches the pool calls
// allowSignal first, and a spec (signal_guard_test.go) fails if either function
// name appears in SQL anywhere else, or a function here skips the check.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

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

const queryCancelBackend = `SELECT pg_cancel_backend($1)`
const queryTerminateBackend = `SELECT pg_terminate_backend($1)`

// The identity check, the guard check and the signal are one statement, so a
// reused PID, or a newer transaction or query on the same backend, is never
// signaled: no row matches unless every scoped column is equal. A NULL column
// matches nothing. The guards are evaluated against the same pg_stat_activity
// row and pg_roles snapshot as the signal, and a hidden backend_type or
// usesysid counts as a refusal. CASE evaluates the signal only when no guard
// refused. refused is NULL when the signal was sent.
const signalByTargetSQL = `SELECT g.refused, CASE WHEN g.refused IS NULL THEN %s(g.pid) END
FROM (
  SELECT a.pid,
    CASE
      WHEN $5::boolean AND a.backend_type IS DISTINCT FROM 'client backend' THEN 'backend_type'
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

var (
	queryCancelByTarget    = fmt.Sprintf(signalByTargetSQL, "pg_cancel_backend")
	queryTerminateByTarget = fmt.Sprintf(signalByTargetSQL, "pg_terminate_backend")
)

// CancelQuery sends pg_cancel_backend for the given PID.
func (d *DB) CancelQuery(ctx context.Context, pid int) error {
	if err := d.allowSignal(); err != nil {
		return err
	}
	var ok bool
	if err := d.pool.QueryRow(ctx, queryCancelBackend, pid).Scan(&ok); err != nil {
		return fmt.Errorf("canceling query for pid %d: %w", pid, err)
	}
	if !ok {
		return fmt.Errorf("pg_cancel_backend(%d) returned false", pid)
	}
	return nil
}

// TerminateBackend sends pg_terminate_backend for the given PID.
func (d *DB) TerminateBackend(ctx context.Context, pid int) error {
	if err := d.allowSignal(); err != nil {
		return err
	}
	var ok bool
	if err := d.pool.QueryRow(ctx, queryTerminateBackend, pid).Scan(&ok); err != nil {
		return fmt.Errorf("terminating backend for pid %d: %w", pid, err)
	}
	if !ok {
		return fmt.Errorf("pg_terminate_backend(%d) returned false", pid)
	}
	return nil
}

// CancelQueryByID cancels the current query of the target, which must match
// exactly. It returns ErrBackendGone, without signaling anything, if no live
// backend matches, and ErrIdentityUnknown if the target cannot be verified.
func (d *DB) CancelQueryByID(ctx context.Context, t Target) error {
	return d.signalByTarget(ctx, queryCancelByTarget, "pg_cancel_backend", t)
}

// TerminateBackendByID terminates the target backend, with the same
// guarantees as CancelQueryByID.
func (d *DB) TerminateBackendByID(ctx context.Context, t Target) error {
	return d.signalByTarget(ctx, queryTerminateByTarget, "pg_terminate_backend", t)
}

func (d *DB) signalByTarget(ctx context.Context, query, fn string, t Target) error {
	if err := d.allowSignal(); err != nil {
		return err
	}
	if !t.Known() {
		return fmt.Errorf("pid %d: %w", t.Backend.PID, ErrIdentityUnknown)
	}
	var start any // NULL unless the target is transaction or query scoped
	if t.Scope != ScopeBackend {
		start = t.Start
	}
	var (
		refused *string
		ok      *bool
	)
	err := d.pool.QueryRow(ctx, query, t.Backend.PID, t.Backend.BackendStart, string(t.Scope), start,
		t.Guard.ClientBackendOnly, t.Guard.NotSuperuser, t.Guard.NotReplication).Scan(&refused, &ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("pid %d (started %s): %w", t.Backend.PID, t.Backend.BackendStart.Format(time.RFC3339Nano), ErrBackendGone)
	}
	if err != nil {
		return fmt.Errorf("%s for pid %d: %w", fn, t.Backend.PID, err)
	}
	if refused != nil {
		return &GuardedError{PID: t.Backend.PID, Reason: *refused}
	}
	if ok == nil || !*ok {
		return fmt.Errorf("%s(%d) returned false", fn, t.Backend.PID)
	}
	return nil
}
