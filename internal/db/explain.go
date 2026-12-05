package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/fraser-isbester/tusk/internal/sqlscan"
)

// EXPLAIN from the monitoring tool.
//
// The statement text comes from the monitored database (pg_stat_activity or
// pg_stat_statements), which means from whoever can run SQL there. It is
// untrusted input to a tool that holds a connection with real privileges, and
// the goal is that handing it to Explain can never run it. No single check is
// trusted to hold that line; each layer below is independently sufficient for
// the failure it names, and each has its own spec.
//
//  1. Refusal before any round trip (PlanExplain): text that is empty, hidden
//     by the server, cut off at track_activity_query_size, made of more than
//     one statement (found with a lexical scanner, not a regular expression
//     over raw text), or not a statement kind EXPLAIN accepts is refused. This
//     is the layer that explains itself to the user; it is also the only one
//     that can say "your text was truncated".
//  2. The option list is a fixed allowlist built from the server version
//     (explainPrefix). Nothing from the statement, the user or the database
//     reaches it, so ANALYZE (which executes) can never be spelled.
//  3. The extended protocol. The statement goes out as one Parse message
//     (pgconn ExecParams), and the server refuses a Parse of more than one
//     command ("cannot insert multiple commands into a prepared statement",
//     42601). The simple protocol would run "EXPLAIN a; DROP TABLE b" as two
//     statements; pgx's Conn.Exec silently uses it when there are no
//     arguments, which is why the statement is not sent through Exec. The one
//     exception is GENERIC_PLAN (see runPlan): its text is first Parsed the
//     same way, so the server still confirms it is one statement, and only
//     then run with the simple protocol, the only one that leaves $n unbound.
//  4. A READ ONLY transaction, always rolled back. Should layers 1 and 3 both
//     fail and a second statement reach the server, a write in it fails with
//     25006 (read_only_sql_transaction). EXPLAIN itself is permitted in it.
//  5. SET LOCAL statement_timeout and lock_timeout, so planning that blocks
//     behind another session's lock (planning takes locks on every relation
//     the statement names) or runs long gives up instead of holding a pooled
//     connection.
//  6. A connection of its own for the duration (Acquire), so none of the
//     above can leak into the pool's other users, and a transaction that did
//     not end cleanly makes the pool destroy the connection on release.
//
// Residual risk, which no layer removes: EXPLAIN without ANALYZE does not run
// the statement, but it does plan it. Planning takes locks (it can wait
// behind, and for a moment be waited on by, other sessions), reads catalogs
// and statistics, and evaluates immutable functions with constant arguments
// (and, for estimates, stable ones). A function wrongly marked IMMUTABLE that
// has side effects other than writing (read-only blocks writes) therefore
// runs, with tusk's role. Volatile functions are never called.

// ExplainSource says where the statement text came from, which decides what
// can be wrong with it.
type ExplainSource int

const (
	// FromActivity is pg_stat_activity.query: the text as the client sent it
	// (placeholders included for extended-protocol statements), cut at
	// track_activity_query_size.
	FromActivity ExplainSource = iota
	// FromStatements is pg_stat_statements.query: normalized, with $n
	// placeholders, never cut at track_activity_query_size.
	FromStatements
)

// Default timeouts for the planning transaction.
const (
	DefaultExplainStatementTimeout = 5 * time.Second
	DefaultExplainLockTimeout      = 2 * time.Second
)

// ExplainRequest is a statement to plan.
type ExplainRequest struct {
	SQL string
	// Database is the database the statement ran in. It must be the one tusk
	// is connected to: planning uses that database's catalogs.
	Database string
	Source   ExplainSource
	// StatementTimeout and LockTimeout bound planning; zero means the defaults.
	StatementTimeout time.Duration
	LockTimeout      time.Duration
}

// ExplainResult is a plan and what it was planned against.
type ExplainResult struct {
	// Plan is the plan as the server prints it (FORMAT TEXT).
	Plan string
	// Statement is exactly the text that was planned: one statement, without
	// its terminating semicolon.
	Statement string
	// Generic is true when the plan is EXPLAIN (GENERIC_PLAN), because the
	// statement has $n placeholders.
	Generic       bool
	Database      string
	Role          string // the role planning ran as: tusk's, not the original session's
	SearchPath    string
	ServerVersion int // server_version_num
}

// ExplainReason is why a statement was refused without being sent.
type ExplainReason int

const (
	// RefuseEmpty: no statement text.
	RefuseEmpty ExplainReason = iota
	// RefuseHidden: the server withheld the text (insufficient privilege).
	RefuseHidden
	// RefuseTruncated: the text was cut off or ends inside a string, comment,
	// quote or parenthesis.
	RefuseTruncated
	// RefuseMultiple: more than one statement.
	RefuseMultiple
	// RefuseKind: not a statement kind EXPLAIN accepts.
	RefuseKind
	// RefuseNeedsGeneric: has $n placeholders and the server is older than 16.
	RefuseNeedsGeneric
	// RefuseOtherDatabase: ran in a database tusk is not connected to.
	RefuseOtherDatabase
	// RefuseUnknownDatabase: the database is not known.
	RefuseUnknownDatabase
)

// ExplainRefusal is returned, without touching the statement, when it cannot
// be explained safely or meaningfully. Message is written for the user.
type ExplainRefusal struct {
	Reason  ExplainReason
	Message string
}

func (e *ExplainRefusal) Error() string { return e.Message }

// ExplainEnv is what planning needs to know about the server and connection.
type ExplainEnv struct {
	ServerVersion   int    // server_version_num
	Database        string // current_database()
	TrackQuerySize  int    // track_activity_query_size, bytes
	StandardStrings bool   // standard_conforming_strings
}

// ExplainPlan is the outcome of PlanExplain: the exact SQL to send.
type ExplainPlan struct {
	SQL       string // EXPLAIN (options) statement
	Statement string // the statement alone
	Generic   bool
}

// explainable are the first words of statements EXPLAIN accepts, restricted to
// those a monitoring tool has any business planning. "(" is a parenthesized
// SELECT. Utility statements (SET, CALL, DO, COMMIT, VACUUM ...) are refused
// here and would be refused by the server as syntax errors anyway.
var explainable = map[string]bool{
	"select": true, "with": true, "values": true, "table": true,
	"insert": true, "update": true, "delete": true, "merge": true, "(": true,
}

// explainPrefix is the EXPLAIN statement head: a fixed list of options chosen
// by server version, never assembled from input. ANALYZE is absent by design.
// GENERIC_PLAN exists from Postgres 16.
func explainPrefix(serverVersion int, generic bool) (string, error) {
	if generic {
		if serverVersion < 160000 {
			return "", errors.New("GENERIC_PLAN needs Postgres 16")
		}
		return "EXPLAIN (GENERIC_PLAN, SETTINGS, FORMAT TEXT)", nil
	}
	return "EXPLAIN (SETTINGS, FORMAT TEXT)", nil
}

// PlanExplain applies layers 1 and 2: it decides whether req may be sent and
// builds the exact EXPLAIN text. It touches nothing; every refusal is an
// *ExplainRefusal.
func PlanExplain(req ExplainRequest, env ExplainEnv) (ExplainPlan, error) {
	refuse := func(r ExplainReason, format string, args ...any) (ExplainPlan, error) {
		return ExplainPlan{}, &ExplainRefusal{Reason: r, Message: fmt.Sprintf(format, args...)}
	}

	text := req.SQL
	switch {
	case strings.TrimSpace(text) == "":
		return refuse(RefuseEmpty, "There is no statement text to explain.")
	case strings.TrimSpace(text) == InsufficientPrivilegeText:
		return refuse(RefuseHidden, "The server hides this statement's text. Its role needs pg_read_all_stats (or pg_monitor) to see statements of other users.")
	}

	switch {
	case req.Database == "":
		return refuse(RefuseUnknownDatabase, "The database this statement ran in is not known (it may have been dropped), so it cannot be planned.")
	case req.Database != env.Database:
		return refuse(RefuseOtherDatabase,
			"This statement ran in database %q, but tusk is connected to %q. Planning needs that database's tables: reconnect to it (profile database, or a new connection string) and try again.",
			req.Database, env.Database)
	}

	if req.Source == FromActivity && truncatedAtLimit(text, env.TrackQuerySize) {
		return refuse(RefuseTruncated,
			"The statement text is cut off: pg_stat_activity keeps only the first %d bytes (track_activity_query_size), and this text is as long as that. Planning a partial statement would fail or mean something else.",
			env.TrackQuerySize-1)
	}

	scan := sqlscan.Scan(text, sqlscan.Options{BackslashEscapes: !env.StandardStrings})
	switch {
	case !scan.Clean:
		return refuse(RefuseTruncated, "The statement text ends inside a string, comment, quote or parenthesis, so it looks cut off. Planning it would fail or mean something else.")
	case len(scan.Statements) == 0:
		return refuse(RefuseEmpty, "There is no statement text to explain.")
	case len(scan.Statements) > 1:
		return refuse(RefuseMultiple,
			"The text contains %d statements separated by semicolons. EXPLAIN plans one statement; tusk will not send several (the rest could otherwise run).", len(scan.Statements))
	case !explainable[scan.First]:
		return refuse(RefuseKind, "EXPLAIN plans SELECT, INSERT, UPDATE, DELETE, MERGE, VALUES and TABLE statements; this one starts with %s.", describeFirst(scan.First))
	}

	generic := scan.HasParams()
	prefix, err := explainPrefix(env.ServerVersion, generic)
	if err != nil {
		return refuse(RefuseNeedsGeneric,
			"This statement has parameter placeholders ($%d), which plain EXPLAIN cannot plan. EXPLAIN (GENERIC_PLAN) needs Postgres 16 or newer; this server is %s.",
			scan.Params[0], VersionString(env.ServerVersion))
	}

	span := scan.Statements[0]
	stmt := text[span.Start:span.End]
	// A newline, so a statement that is itself a comment-led line cannot
	// swallow the options.
	return ExplainPlan{SQL: prefix + "\n" + stmt, Statement: stmt, Generic: generic}, nil
}

func describeFirst(w string) string {
	if w == "" {
		return "something that is not a SQL keyword"
	}
	return strings.ToUpper(w)
}

// truncatedAtLimit reports a pg_stat_activity text that has the length of a
// truncated one. The server stores at most track_activity_query_size-1 bytes,
// cutting back to a character boundary, so a multi-byte character at the cut
// can leave the text a few bytes short of that. A text that long may be
// complete by coincidence; refusing it is the safe error.
func truncatedAtLimit(text string, size int) bool {
	if size <= 0 {
		return false
	}
	const maxCharBytes = 4
	n := len(text)
	if n >= size-1 {
		return true
	}
	return n >= size-maxCharBytes && !isASCII(text)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// VersionString renders server_version_num (160004) as 16.4. Tusk needs 14 or
// newer, which all use the two-part form.
func VersionString(num int) string {
	return fmt.Sprintf("%d.%d", num/10000, num%10000)
}

const explainEnvSQL = `
SELECT current_database(),
       current_user::text,
       current_setting('server_version_num')::int,
       (SELECT setting::int FROM pg_settings WHERE name = 'track_activity_query_size'),
       current_setting('standard_conforming_strings') = 'on',
       current_setting('search_path')
`

// Explain plans req.SQL with plain EXPLAIN (never ANALYZE) and returns the
// text plan. A statement that may not be explained comes back as an
// *ExplainRefusal; a server error (permission denied, a timeout, a missing
// object) is returned as the pgx error, to be classified by SQLSTATE.
//
// It runs on a connection of its own for the duration; see the layers above.
func (d *DB) Explain(ctx context.Context, req ExplainRequest) (*ExplainResult, error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquiring a connection: %w", err)
	}
	// Release hands the connection back; the pool destroys one that is
	// closed, busy or still inside a transaction.
	defer conn.Release()
	return explainOn(ctx, conn.Conn(), req)
}

// explainOn runs the planning transaction on conn.
func explainOn(ctx context.Context, conn *pgx.Conn, req ExplainRequest) (*ExplainResult, error) {
	stmtTimeout, lockTimeout := req.StatementTimeout, req.LockTimeout
	if stmtTimeout <= 0 {
		stmtTimeout = DefaultExplainStatementTimeout
	}
	if lockTimeout <= 0 {
		lockTimeout = DefaultExplainLockTimeout
	}
	// The server enforces both timeouts; this bound only guards a connection
	// that has stopped answering. It must be longer than either.
	ctx, cancel := context.WithTimeout(ctx, stmtTimeout+lockTimeout+5*time.Second)
	defer cancel()

	if err := beginPlanning(ctx, conn, stmtTimeout, lockTimeout); err != nil {
		rollback(conn)
		return nil, err
	}
	defer rollback(conn)

	var (
		env  ExplainEnv
		role string
		path string
	)
	if err := conn.QueryRow(ctx, explainEnvSQL).Scan(&env.Database, &role, &env.ServerVersion, &env.TrackQuerySize, &env.StandardStrings, &path); err != nil {
		return nil, fmt.Errorf("reading server settings: %w", err)
	}

	plan, err := PlanExplain(req, env)
	if err != nil {
		return nil, err
	}

	lines, err := runPlan(ctx, conn, plan.SQL, plan.Generic)
	if err != nil {
		return nil, err
	}
	return &ExplainResult{
		Plan:          strings.Join(lines, "\n"),
		Statement:     plan.Statement,
		Generic:       plan.Generic,
		Database:      env.Database,
		Role:          role,
		SearchPath:    path,
		ServerVersion: env.ServerVersion,
	}, nil
}

// beginPlanning starts the planning transaction: layers 4 and 5, in one round
// trip. Every value is an integer formatted here; nothing from the request is
// in these statements. LOCAL settings end with the transaction, so they never
// outlive it on a pooled connection.
func beginPlanning(ctx context.Context, conn *pgx.Conn, stmtTimeout, lockTimeout time.Duration) error {
	_, err := conn.Exec(ctx, fmt.Sprintf(
		"BEGIN READ ONLY; SET LOCAL statement_timeout = %d; SET LOCAL lock_timeout = %d",
		stmtTimeout.Milliseconds(), lockTimeout.Milliseconds()))
	return err
}

// runPlan sends sql and returns the first column of every row, which for
// EXPLAIN FORMAT TEXT is one plan line each.
//
// Layer 3 is the extended protocol, which carries one statement: the server
// rejects a text of several commands at Parse (42601). Plain EXPLAIN runs that
// way, with ExecParams.
//
// A GENERIC_PLAN statement cannot. Extended Bind must supply a value for every
// $n, and a bound value (even NULL) is constant-folded into a custom plan, so
// the result is not the generic plan. Only the simple protocol leaves $n
// unbound. For that case runPlan first Parses the identical text with the
// extended protocol (Prepare: Parse and Describe, nothing executed), so the
// server itself confirms the text is one statement, then runs it with the
// simple protocol. The remaining guards (scanner, read-only transaction) apply
// to both.
func runPlan(ctx context.Context, conn *pgx.Conn, sql string, generic bool) ([]string, error) {
	var (
		rows [][][]byte
		err  error
	)
	if generic {
		if _, err = conn.PgConn().Prepare(ctx, "", sql, nil); err != nil {
			return nil, err
		}
		rows, err = simplePlan(ctx, conn, sql)
	} else {
		res := conn.PgConn().ExecParams(ctx, sql, nil, nil, nil, nil).Read()
		rows, err = res.Rows, res.Err
	}
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		if len(row) > 0 {
			lines = append(lines, string(row[0]))
		}
	}
	return lines, nil
}

func simplePlan(ctx context.Context, conn *pgx.Conn, sql string) ([][][]byte, error) {
	results, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	if err != nil {
		return nil, err
	}
	var rows [][][]byte
	for _, r := range results {
		if r.Err != nil {
			return nil, r.Err
		}
		rows = append(rows, r.Rows...)
	}
	return rows, nil
}

// rollback ends the planning transaction, whatever state it is in. It uses a
// context of its own because the caller's may be the reason for the failure. A
// failed rollback closes the connection, so a transaction that did not end
// cannot reach another user of the pool.
func rollback(conn *pgx.Conn) {
	if conn.IsClosed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, "ROLLBACK"); err != nil {
		_ = conn.Close(ctx)
	}
}

// IsPgError reports whether err is a server error with the given SQLSTATE.
func IsPgError(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
