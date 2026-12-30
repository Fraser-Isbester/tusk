package client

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
//     25006 (read_only_sql_transaction). EXPLAIN itself is permitted in it. It
//     is not a defense against code run while planning: it does not stop COPY
//     ... TO PROGRAM or other effects that are not table writes (see below).
//  5. SET LOCAL statement_timeout and lock_timeout, so planning that blocks
//     behind another session's lock (planning takes locks on every relation
//     the statement names) or runs long gives up instead of holding a pooled
//     connection.
//  6. A connection of its own that is destroyed afterwards. Layers 1-5 stop the
//     statement from being run; they do not make planning safe (see below),
//     so the connection is treated as having run hostile code. After
//     planning, success or failure, it is closed and never goes back to the
//     pool: ROLLBACK ends the transaction but not session state (advisory
//     locks, set_config(..., false), temp objects, listeners). explainOn still
//     issues the ROLLBACK first, so locks are released promptly and the
//     connection is clean if a caller reuses it; the destruction is what the
//     pool relies on.
//
// Residual risk, which no layer removes, and which is why a privileged role
// must confirm each time (ExplainRequest.ConfirmedRisk): EXPLAIN without
// ANALYZE does not run the statement, but planning evaluates functions, and
// not only those visible in the statement text. The planner folds calls to
// IMMUTABLE functions with constant arguments (and, for estimates, STABLE
// ones) and it does so for expressions it reads from the catalog: partial-index
// predicates, column defaults, generated columns, check constraints, view and
// row-level-security expressions. Explaining an innocent
// "SELECT * FROM orders WHERE id = 1" can therefore run a function nobody put
// in the statement. Such a function can be declared IMMUTABLE and call
// anything, including VOLATILE code. A READ ONLY transaction does not stop
// that code from doing what is not transactional or not a write: COPY ... TO
// PROGRAM, advisory locks, set_config, calls out of the database. So EXPLAIN
// can run arbitrary code with tusk's privileges: as the server's operating
// system user when tusk's role is a superuser or can execute server programs.
// Nothing in tusk can tell a harmless function from a hostile one.
//
// The guard is therefore about who is asking: Privileged (superuser, or a
// member of pg_execute_server_program or pg_write_server_files) makes Explain
// refuse (RefuseNeedsConfirmation) unless the request says the person was
// told and confirmed. A role that is not privileged can still be harmed by,
// and can still harm, what it can reach (locks, resource use), but cannot run
// programs on the server.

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
	// ConfirmedRisk says the person has been told that planning can run
	// arbitrary code with tusk's privileges and chose to go on. It is only
	// consulted when the role is Privileged; it is never remembered between
	// requests.
	ConfirmedRisk bool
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
	Privileged    bool   // the role could run programs on the server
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
	// RefuseNeedsConfirmation: tusk's role is privileged (see ExplainEnv)
	// and the request does not carry ConfirmedRisk.
	RefuseNeedsConfirmation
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
	Role            string // current_user
	TrackQuerySize  int    // track_activity_query_size, bytes
	StandardStrings bool   // standard_conforming_strings
	// Privileged is true when the connected role is a superuser or a member
	// of pg_execute_server_program or pg_write_server_files: the roles for
	// which running code during planning reaches the server's operating
	// system. A role that cannot be looked up counts as privileged.
	Privileged bool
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

	if env.Privileged && !req.ConfirmedRisk {
		return refuse(RefuseNeedsConfirmation,
			"Planning can run arbitrary code with tusk's privileges, and tusk's role (%s) is powerful enough to reach the server's operating system. It was not confirmed.", env.Role)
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

// privilegedSQL is true for a role whose code could reach the server's
// operating system: a superuser, or a (possibly non-inheriting) member of
// pg_execute_server_program or pg_write_server_files. MEMBER, not USAGE, so a
// role that can SET ROLE into one counts. No row for current_user means the
// check could not be made, which counts as privileged.
const privilegedSQL = `COALESCE((
	SELECT r.rolsuper
	    OR pg_has_role(r.oid, 'pg_execute_server_program', 'MEMBER')
	    OR pg_has_role(r.oid, 'pg_write_server_files', 'MEMBER')
	FROM pg_roles r WHERE r.rolname = current_user), true)`

const explainEnvSQL = `
SELECT current_database(),
       current_user::text,
       current_setting('server_version_num')::int,
       (SELECT setting::int FROM pg_settings WHERE name = 'track_activity_query_size'),
       current_setting('standard_conforming_strings') = 'on',
       current_setting('search_path'),
       ` + privilegedSQL + `
`

// ExplainPrivileged reports whether tusk's role is one for which planning
// can reach the server's operating system, so the caller can ask for
// confirmation before it plans. Callers treat an error as true.
func (d *DB) ExplainPrivileged(ctx context.Context) (bool, error) {
	var priv bool
	if err := d.pool.QueryRow(ctx, "SELECT "+privilegedSQL).Scan(&priv); err != nil {
		return true, err
	}
	return priv, nil
}

// Explain plans req.SQL with plain EXPLAIN (never ANALYZE) and returns the
// text plan. A statement that may not be explained comes back as an
// *ExplainRefusal; a server error (permission denied, a timeout, a missing
// object) is returned as the pgx error, to be classified by SQLSTATE.
//
// It runs on a connection of its own and, once planning has been attempted,
// destroys that connection instead of returning it to the pool (layer 6).
func (d *DB) Explain(ctx context.Context, req ExplainRequest) (*ExplainResult, error) {
	pc, err := d.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquiring a connection: %w", err)
	}
	res, tainted, err := explainOn(ctx, pc.Conn(), req)
	if !tainted {
		// Refused or failed before any planning ran: only catalog reads
		// happened, and the transaction was rolled back.
		pc.Release()
		return res, err
	}
	// Hijack takes the connection out of the pool, which opens a fresh one
	// when it is next needed. Closing it ends the backend, and with it
	// whatever planning left in the session.
	raw := pc.Hijack()
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = raw.Close(closeCtx)
	return res, err
}

// explainOn runs the planning transaction on conn.
//
// tainted is true once planning was attempted: from then on, code the
// statement or the catalog can reach may have run on conn, and it must not be
// reused. The deferred rollback ends the transaction in every case.
func explainOn(ctx context.Context, conn *pgx.Conn, req ExplainRequest) (res *ExplainResult, tainted bool, err error) {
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
		return nil, false, err
	}
	defer rollback(conn)

	var (
		env  ExplainEnv
		path string
	)
	if err := conn.QueryRow(ctx, explainEnvSQL).Scan(&env.Database, &env.Role, &env.ServerVersion, &env.TrackQuerySize, &env.StandardStrings, &path, &env.Privileged); err != nil {
		return nil, false, fmt.Errorf("reading server settings: %w", err)
	}

	plan, err := PlanExplain(req, env)
	if err != nil {
		return nil, false, err
	}

	// From here the server plans the statement, and may run code doing so.
	lines, err := runPlan(ctx, conn, plan.SQL, plan.Generic)
	if err != nil {
		return nil, true, err
	}
	return &ExplainResult{
		Plan:          strings.Join(lines, "\n"),
		Statement:     plan.Statement,
		Generic:       plan.Generic,
		Database:      env.Database,
		Role:          env.Role,
		Privileged:    env.Privileged,
		SearchPath:    path,
		ServerVersion: env.ServerVersion,
	}, true, nil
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
