package client

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"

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
	readOnly bool
	database string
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

	// readOnly makes every method that would signal a backend return
	// ErrReadOnly. See allowSignal.
	readOnly bool

	// own holds the backend PIDs of this pool's connections, so rules can
	// recognize tusk's own sessions without trusting application_name alone.
	own sync.Map
}

// WithDatabase connects to name instead of the database in the connection
// string, keeping the same host, role and credentials. It is how :db reaches
// another database on the server a profile already points at.
func WithDatabase(name string) Option { return func(o *options) { o.database = name } }

// WithReadOnly makes the DB refuse to cancel queries or terminate backends:
// CancelQueryByID and TerminateBackendByID return ErrReadOnly without
// contacting the server. Use it for readonly profiles.
func WithReadOnly() Option { return func(o *options) { o.readOnly = true } }

// New creates a new connection pool to the PostgreSQL instance identified by
// connString. The pool is limited to 5 connections and each connection sets a
// 5-second statement_timeout on creation.
func New(connString string, opts ...Option) (*DB, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	d := &DB{readOnly: o.readOnly}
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
	if o.database != "" {
		cfg.ConnConfig.Database = o.database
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
