package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// StatStatementsState describes whether pg_stat_statements can be queried.
type StatStatementsState string

const (
	// StatStatementsOK means the extension is installed and its view is readable.
	StatStatementsOK StatStatementsState = "ok"
	// StatStatementsMissing means CREATE EXTENSION has not been run in this database.
	StatStatementsMissing StatStatementsState = "missing"
	// StatStatementsNotPreloaded means the extension exists but the library is
	// absent from shared_preload_libraries, so selecting from the view fails.
	// Only reported when the setting is visible to the connecting role.
	StatStatementsNotPreloaded StatStatementsState = "not_preloaded"
	// StatStatementsUnreadable means the extension is installed but the role
	// lacks SELECT on the view.
	StatStatementsUnreadable StatStatementsState = "unreadable"
)

// Capabilities describes what the connecting role is allowed to see and do.
type Capabilities struct {
	User string `json:"user"`
	// Superuser is rolsuper for the connecting role.
	Superuser bool `json:"superuser"`
	// ReadAllStats is true when the role has the privileges of pg_read_all_stats
	// (directly, via pg_monitor, or as superuser), so other users' sessions show
	// query text, state and timestamps.
	ReadAllStats bool `json:"read_all_stats"`
	// SignalBackend is true when the role may cancel/terminate other users'
	// sessions (pg_signal_backend or superuser). pg_signal_backend cannot
	// signal superuser-owned sessions.
	SignalBackend    bool                `json:"signal_backend"`
	StatStatements   StatStatementsState `json:"stat_statements"`
	InRecovery       bool                `json:"in_recovery"`
	ServerVersionNum int                 `json:"server_version_num"`
}

// Problem is one degraded feature with its remedy.
type Problem struct {
	Feature string `json:"feature"`
	Impact  string `json:"impact"`
	Fix     string `json:"fix"`
}

// Check is the outcome for one feature, healthy or not. Impact and Fix are
// set only when OK is false.
type Check struct {
	Feature string
	OK      bool
	Impact  string
	Fix     string
}

// Predefined roles are looked up through pg_roles so an absent name yields NULL
// (treated as false) instead of the "role does not exist" error that
// pg_has_role(user, 'missing_role', ...) raises. USAGE, not MEMBER, because a
// NOINHERIT role that is a member of pg_monitor does not hold its privileges
// until SET ROLE. pg_read_all_stats and pg_signal_backend exist on every
// supported version (PostgreSQL 14-18). Superusers satisfy pg_has_role for any
// role, but rolsuper is also reported explicitly.
const queryCapabilities = `
SELECT
  current_user::text,
  COALESCE((SELECT rolsuper FROM pg_roles WHERE rolname = current_user), false),
  COALESCE((SELECT pg_has_role(current_user, oid, 'USAGE') FROM pg_roles WHERE rolname = 'pg_read_all_stats'), false),
  COALESCE((SELECT pg_has_role(current_user, oid, 'USAGE') FROM pg_roles WHERE rolname = 'pg_signal_backend'), false),
  current_setting('server_version_num')::int,
  pg_is_in_recovery(),
  EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_stat_statements'),
  COALESCE(has_table_privilege(current_user, to_regclass('pg_stat_statements'), 'SELECT'), false),
  (SELECT setting FROM pg_settings WHERE name = 'shared_preload_libraries')`

// Capabilities probes the connecting role's privileges with a single catalog
// query.
func (d *DB) Capabilities(ctx context.Context) (Capabilities, error) {
	var (
		c         Capabilities
		super     bool
		readStats bool
		signal    bool
		installed bool
		readable  bool
		preload   *string
	)
	if err := d.pool.QueryRow(ctx, queryCapabilities).Scan(
		&c.User, &super, &readStats, &signal, &c.ServerVersionNum, &c.InRecovery,
		&installed, &readable, &preload,
	); err != nil {
		return Capabilities{}, fmt.Errorf("probing capabilities: %w", err)
	}
	c.Superuser = super
	c.ReadAllStats = super || readStats
	c.SignalBackend = super || signal

	switch {
	case !installed:
		c.StatStatements = StatStatementsMissing
	case preload != nil && !preloadsStatStatements(*preload):
		c.StatStatements = StatStatementsNotPreloaded
	case !readable:
		c.StatStatements = StatStatementsUnreadable
	default:
		c.StatStatements = StatStatementsOK
	}
	return c, nil
}

func preloadsStatStatements(list string) bool {
	for _, lib := range strings.Split(list, ",") {
		if strings.Trim(strings.TrimSpace(lib), `"`) == "pg_stat_statements" {
			return true
		}
	}
	return false
}

// QuoteIdent quotes s as a SQL identifier, always, doubling embedded quotes.
func QuoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// Checks returns the outcome for every feature, in display order.
func (c Capabilities) Checks() []Check {
	user := QuoteIdent(c.User)
	checks := []Check{
		{Feature: "See other users' sessions (pg_read_all_stats)", OK: c.ReadAllStats},
		{Feature: "Cancel/terminate other users' sessions (pg_signal_backend)", OK: c.SignalBackend},
		{Feature: "Slow-query statistics (pg_stat_statements)", OK: c.StatStatements == StatStatementsOK},
	}
	if !checks[0].OK {
		checks[0].Impact = "Query text, state and timestamps are blank for other users' sessions"
		checks[0].Fix = fmt.Sprintf("GRANT pg_read_all_stats TO %s;", user)
	}
	if !checks[1].OK {
		checks[1].Impact = "Cancel/terminate fails on other users' sessions, including rule actions"
		checks[1].Fix = fmt.Sprintf("GRANT pg_signal_backend TO %s;", user)
	}
	if !checks[2].OK {
		switch c.StatStatements {
		case StatStatementsNotPreloaded:
			checks[2].Impact = "The pg_stat_statements view exists but cannot be queried; slow-query statistics are unavailable"
			checks[2].Fix = "Add pg_stat_statements to shared_preload_libraries and restart PostgreSQL"
		case StatStatementsUnreadable:
			checks[2].Impact = "pg_stat_statements is installed but not readable by this role"
			checks[2].Fix = fmt.Sprintf("GRANT pg_read_all_stats TO %s;", user)
		default:
			checks[2].Impact = "Slow-query statistics are unavailable"
			checks[2].Fix = "CREATE EXTENSION pg_stat_statements; (also requires shared_preload_libraries)"
		}
	}
	return checks
}

// Problems lists the degraded features, empty when fully capable.
func (c Capabilities) Problems() []Problem {
	var out []Problem
	for _, ch := range c.Checks() {
		if !ch.OK {
			out = append(out, Problem{Feature: ch.Feature, Impact: ch.Impact, Fix: ch.Fix})
		}
	}
	return out
}

// sqlStateInsufficientPrivilege is the SQLSTATE PostgreSQL raises when a role
// may not signal a backend.
const sqlStateInsufficientPrivilege = "42501"

// ErrInsufficientPrivilege is matched by errors.Is for signal failures caused
// by missing privileges.
var ErrInsufficientPrivilege = errors.New("insufficient privilege")

// signalError converts a pg_cancel_backend/pg_terminate_backend failure. A
// SQLSTATE 42501 becomes an actionable message; anything else keeps its
// original context. Classification never inspects message text.
func signalError(action string, pid int, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == sqlStateInsufficientPrivilege {
		return fmt.Errorf("%w: cannot %s pid %d; the connecting role needs pg_signal_backend (GRANT pg_signal_backend TO <role>; see `tusk doctor`), which still cannot signal superuser sessions: %w",
			ErrInsufficientPrivilege, action, pid, err)
	}
	return fmt.Errorf("%s pid %d: %w", action, pid, err)
}
