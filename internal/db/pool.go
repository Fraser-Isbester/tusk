package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB wraps a pgxpool.Pool and provides query helpers for Tusk.
type DB struct {
	pool *pgxpool.Pool
}

// Option customizes New.
type Option func(*pgxpool.Config)

// WithDatabase connects to name instead of the database in the connection
// string, keeping the same host, role and credentials. It is how :db reaches
// another database on the server a profile already points at.
func WithDatabase(name string) Option {
	return func(cfg *pgxpool.Config) {
		if name != "" {
			cfg.ConnConfig.Database = name
		}
	}
}

// New creates a new connection pool to the PostgreSQL instance identified by
// connString. The pool is limited to 5 connections and each connection sets a
// 5-second statement_timeout on creation.
func New(connString string, opts ...Option) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}
	for _, o := range opts {
		o(cfg)
	}

	cfg.MaxConns = 5

	cfg.ConnConfig.RuntimeParams["application_name"] = "tusk"

	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET statement_timeout = '5s'")
		return err
	}

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}

	return &DB{pool: pool}, nil
}

// Close releases all connections in the pool.
func (d *DB) Close() {
	d.pool.Close()
}

// Pool returns the underlying pgxpool.Pool.
func (d *DB) Pool() *pgxpool.Pool {
	return d.pool
}

// Database returns the name of the database the pool connects to.
func (d *DB) Database() string {
	return d.pool.Config().ConnConfig.Database
}

// ListDatabases returns the databases that accept connections and are not
// templates, sorted by name.
func (d *DB) ListDatabases(ctx context.Context) ([]string, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname`)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("scanning database: %w", err)
		}
		names = append(names, n)
	}
	return names, rows.Err()
}
