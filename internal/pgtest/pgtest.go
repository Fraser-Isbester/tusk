// Package pgtest provisions throwaway PostgreSQL databases and client sessions
// for integration tests. It is imported only from _test files.
//
// Integration tests run when TUSK_TEST_DSN points at a server the tests may
// create databases and roles on (e.g. postgres://postgres:postgres@localhost:5432/postgres).
// When it is unset they skip, unless TUSK_TEST_REQUIRE_DB is set (CI), in which
// case they fail — so a misconfigured pipeline can't silently go green.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	EnvDSN     = "TUSK_TEST_DSN"
	EnvRequire = "TUSK_TEST_REQUIRE_DB"
)

// Resolve returns the admin DSN, or "" when integration tests are not
// configured. required reports whether an empty DSN must fail rather than skip.
func Resolve() (dsn string, required bool) {
	return os.Getenv(EnvDSN), os.Getenv(EnvRequire) != ""
}

// UniqueName returns prefix plus a random suffix, safe as an unquoted identifier.
// pg_stat_activity and roles are cluster-wide, so every test that observes them
// tags its sessions with a unique application_name to avoid cross-talk.
func UniqueName(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// TempDB is a database created for one suite and dropped afterwards.
type TempDB struct {
	Name     string
	DSN      string
	adminDSN string
}

// CreateDatabase creates a fresh database on the server behind adminDSN.
func CreateDatabase(ctx context.Context, adminDSN string) (*TempDB, error) {
	name := UniqueName("tusk_test")
	// Retarget first: a DSN we can't rewrite must fail before a database
	// exists that nobody holds a handle to drop.
	dsn, err := WithDatabase(adminDSN, name)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return nil, fmt.Errorf("connecting as admin: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	// template0, not the default template1: a shared server's template1 may
	// carry extensions (pg_stat_statements) or tables that break the specs'
	// assumptions about an empty database.
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE template0"); err != nil {
		return nil, fmt.Errorf("creating %s: %w", name, err)
	}
	return &TempDB{Name: name, DSN: dsn, adminDSN: adminDSN}, nil
}

// Drop force-drops the database, terminating any sessions a failed test left behind.
func (t *TempDB) Drop(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, t.adminDSN)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+t.Name+" WITH (FORCE)")
	return err
}

// WithDatabase retargets a URL-form DSN at database by appending a dbname
// query parameter: pgx lets the query override the path, and the last
// occurrence of a key wins. Appending, rather than parsing and re-encoding
// with net/url, leaves every other byte as pgx would read it ('+' and '#'
// are literal data to pgx, but not to net/url). database must not need
// percent-encoding; UniqueName's output never does.
func WithDatabase(dsn, database string) (string, error) {
	rest, ok := strings.CutPrefix(dsn, "postgres://")
	if !ok {
		rest, ok = strings.CutPrefix(dsn, "postgresql://")
	}
	if !ok {
		return "", fmt.Errorf("%s must be a postgres:// URL", EnvDSN)
	}
	// Like pgx, treat an '@' before the first '/' as the end of userinfo, so
	// a '?' in a password doesn't count as the start of the query.
	if i := strings.IndexAny(rest, "@/"); i >= 0 && rest[i] == '@' {
		rest = rest[i+1:]
	}
	sep := "?"
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		sep = "&"
		if q := rest[i+1:]; q == "" || strings.HasSuffix(q, "&") {
			sep = ""
		}
	}
	return dsn + sep + "dbname=" + database, nil
}

// Client opens a dedicated connection that plays the role of an application
// backend. Unlike db.New's pool it has no statement_timeout, so it can hold
// locks or sleep for as long as a test needs.
func Client(ctx context.Context, dsn, appName string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["application_name"] = appName
	return pgx.ConnectConfig(ctx, cfg)
}

// Background runs sql on conn in a goroutine and delivers its result, then
// closes the channel so later receives (e.g. in cleanup) never block. Use it
// for statements expected to block (lock waits, pg_sleep).
func Background(ctx context.Context, conn *pgx.Conn, sql string) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, sql)
		ch <- err
		close(ch)
	}()
	return ch
}
