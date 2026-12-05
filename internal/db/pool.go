package db

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB wraps a pgxpool.Pool and provides query helpers for Tusk.
type DB struct {
	pool *pgxpool.Pool

	// readOnly makes every method that would signal a backend return
	// ErrReadOnly. See allowSignal.
	readOnly bool

	// own holds the backend PIDs of this pool's connections, so rules can
	// recognize tusk's own sessions without trusting application_name alone.
	own sync.Map
}

// Option configures a DB.
type Option func(*DB)

// WithReadOnly makes the DB refuse to cancel queries or terminate backends:
// CancelQuery, TerminateBackend, CancelQueryByID and TerminateBackendByID return
// ErrReadOnly without contacting the server. Use it for readonly profiles.
func WithReadOnly() Option { return func(d *DB) { d.readOnly = true } }

// New creates a new connection pool to the PostgreSQL instance identified by
// connString. The pool is limited to 3 connections and each connection sets a
// 2-second statement_timeout on creation.
func New(connString string, opts ...Option) (*DB, error) {
	d := &DB{}
	for _, o := range opts {
		o(d)
	}
	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}

	cfg.MaxConns = 5

	cfg.ConnConfig.RuntimeParams["application_name"] = "tusk"

	cfg.AfterConnect = d.afterConnect
	cfg.BeforeClose = func(conn *pgx.Conn) {
		d.own.Delete(int(conn.PgConn().PID()))
	}

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}

	d.pool = pool
	return d, nil
}

// Close releases all connections in the pool.
func (d *DB) Close() {
	d.pool.Close()
}

// Pool returns the underlying pgxpool.Pool.
func (d *DB) Pool() *pgxpool.Pool {
	return d.pool
}

// ReadOnly reports whether the DB refuses to signal backends.
func (d *DB) ReadOnly() bool { return d.readOnly }

// OwnBackend reports whether pid is one of this pool's own connections.
func (d *DB) OwnBackend(pid int) bool {
	_, ok := d.own.Load(pid)
	return ok
}

// afterConnect prepares a new pool connection and records it as tusk's own.
func (d *DB) afterConnect(ctx context.Context, conn *pgx.Conn) error {
	pid := int(conn.PgConn().PID())
	d.own.Store(pid, struct{}{})
	if _, err := conn.Exec(ctx, "SET statement_timeout = '5s'"); err != nil {
		// pgxpool closes the connection without calling BeforeClose.
		d.own.Delete(pid)
		return err
	}
	return nil
}
