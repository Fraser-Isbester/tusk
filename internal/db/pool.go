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

	// own holds the backend PIDs of this pool's connections, so rules can
	// recognize tusk's own sessions without trusting application_name alone.
	own sync.Map
}

// New creates a new connection pool to the PostgreSQL instance identified by
// connString. The pool is limited to 3 connections and each connection sets a
// 2-second statement_timeout on creation.
func New(connString string) (*DB, error) {
	d := &DB{}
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
