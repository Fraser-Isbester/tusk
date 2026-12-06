package db

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PasswordSource supplies the password for one new physical connection. It is
// called every time the pool dials, so short-lived credentials (IAM tokens,
// Vault leases) are fresh even when the pool outlives them. An empty password
// with a nil error means "no opinion": whatever the connection string (or
// libpq's pgpass/PGPASSWORD lookup) resolved is kept. Errors must not contain
// the password.
type PasswordSource func(ctx context.Context) (string, error)

// Option customizes New.
type Option func(*options)

type options struct {
	password PasswordSource
}

// WithPasswordSource makes the pool ask src for the password on every new
// connection. A nil src is ignored.
func WithPasswordSource(src PasswordSource) Option {
	return func(o *options) { o.password = src }
}

// redactParseError drops the connection string from pgx's parse errors: pgx
// redacts passwords only on a best-effort basis, and net/url quotes the whole
// URL. What remains is the reason (e.g. invalid URL escape "%zz").
func redactParseError(err error) error {
	var pe *pgconn.ParseConfigError
	if errors.As(err, &pe) {
		inner := pe.Unwrap()
		if inner == nil {
			return errors.New("invalid connection string")
		}
		err = inner
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// DB wraps a pgxpool.Pool and provides query helpers for Tusk.
type DB struct {
	pool *pgxpool.Pool
}

// New creates a new connection pool to the PostgreSQL instance identified by
// connString. The pool is limited to 3 connections and each connection sets a
// 2-second statement_timeout on creation.
func New(connString string, opts ...Option) (*DB, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", redactParseError(err))
	}

	if src := o.password; src != nil {
		// BeforeConnect receives a per-dial copy of the ConnConfig, so the
		// password never lands in the shared config or in the DSN.
		cfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
			pw, err := src(ctx)
			if err != nil {
				return fmt.Errorf("obtaining password: %w", err)
			}
			if pw != "" {
				cc.Password = pw
			}
			return nil
		}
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
