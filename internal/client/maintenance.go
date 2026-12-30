package client

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Maintenance state of one database: what vacuum, analyze and friends are
// doing now, which tables and databases are closest to needing them, and what
// holds back the cleanup.

// WraparoundXIDs is the age at which a transaction ID counter wraps: 2^31.
// A database whose oldest unfrozen XID reaches it stops accepting writes.
const WraparoundXIDs = int64(1) << 31

// MaintenanceJob is one running vacuum, analyze, create index or cluster, read
// from the pg_stat_progress_* views.
type MaintenanceJob struct {
	// Kind is vacuum, analyze, create index or cluster.
	Kind string
	// Command is what the progress view reports for create index and cluster
	// (CREATE INDEX, REINDEX, CLUSTER, VACUUM FULL); empty for the others.
	Command  string
	PID      int
	User     string
	Database string
	// Table is the relation, when it is in the database tusk is connected to;
	// empty for a job in another database (its OID means nothing here).
	Table string
	Phase string

	// BlocksDone and BlocksTotal count the blocks the current scan has covered
	// out of the whole. They are nil when the server does not report them,
	// and zero for the phases that count something else (index builds count
	// tuples after the table scan).
	BlocksDone  *int64
	BlocksTotal *int64
	// IndexPasses is the number of index vacuum passes (vacuum), or index
	// rebuilds (cluster).
	IndexPasses int64

	// Duration is how long the statement has been running; nil if the session
	// is not visible.
	Duration *time.Duration
	// Autovacuum is set for a job run by an autovacuum worker.
	Autovacuum bool
	// Wraparound is set for an autovacuum that runs "to prevent wraparound":
	// it cannot be canceled by a conflicting lock and means the table is
	// close to the XID limit.
	Wraparound bool
	// Hidden is set when the server withheld the job's details (the role may
	// not see other roles' progress).
	Hidden bool
}

// Percent is how far the job's scan has got, in [0, 100], and false when the
// server gave no block counts to work it out from.
func (j MaintenanceJob) Percent() (float64, bool) {
	if j.BlocksDone == nil || j.BlocksTotal == nil || *j.BlocksTotal <= 0 {
		return 0, false
	}
	p := float64(*j.BlocksDone) / float64(*j.BlocksTotal) * 100
	return min(max(p, 0), 100), true
}

// DatabaseAge is a database's age(datfrozenxid): how many transactions have
// started since its oldest unfrozen XID.
type DatabaseAge struct {
	Name   string
	XIDAge int64
}

// FreezePercent is the age as a percentage of autovacuum_freeze_max_age, the
// age at which autovacuum is forced to freeze whether or not it is enabled.
func (d DatabaseAge) FreezePercent(freezeMaxAge int64) float64 {
	return percentOf(d.XIDAge, freezeMaxAge)
}

// WraparoundPercent is the age as a percentage of the 2^31 wraparound limit.
func (d DatabaseAge) WraparoundPercent() float64 { return percentOf(d.XIDAge, WraparoundXIDs) }

// TableMaintenance is a table's vacuum and freeze state.
type TableMaintenance struct {
	Schema string
	Name   string
	Live   int64
	Dead   int64

	LastVacuum      *time.Time
	LastAutovacuum  *time.Time
	LastAnalyze     *time.Time
	LastAutoanalyze *time.Time

	// XIDAge is age(relfrozenxid), or its TOAST table's if that is older.
	XIDAge int64
	// FreezeMaxAge is the table's effective autovacuum_freeze_max_age: its own
	// storage parameter if set, else the server setting.
	FreezeMaxAge int64
}

// DeadRatio is dead tuples as a fraction of all tuples, in [0, 1].
func (t TableMaintenance) DeadRatio() float64 {
	if t.Dead <= 0 {
		return 0
	}
	return float64(t.Dead) / float64(t.Live+t.Dead)
}

// FreezePercent is the XID age as a percentage of the table's freeze max age.
func (t TableMaintenance) FreezePercent() float64 { return percentOf(t.XIDAge, t.FreezeMaxAge) }

// WraparoundPercent is the XID age as a percentage of the 2^31 limit.
func (t TableMaintenance) WraparoundPercent() float64 { return percentOf(t.XIDAge, WraparoundXIDs) }

// LastVacuumed is the later of the manual and automatic vacuum times.
func (t TableMaintenance) LastVacuumed() *time.Time { return later(t.LastVacuum, t.LastAutovacuum) }

// LastAnalyzed is the later of the manual and automatic analyze times.
func (t TableMaintenance) LastAnalyzed() *time.Time { return later(t.LastAnalyze, t.LastAutoanalyze) }

func percentOf(n, of int64) float64 {
	if of <= 0 || n <= 0 {
		return 0
	}
	return float64(n) / float64(of) * 100
}

func later(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case b.After(*a):
		return b
	}
	return a
}

// HolderKind is what is holding an xmin horizon back.
type HolderKind string

const (
	HolderSession         HolderKind = "session"
	HolderPrepared        HolderKind = "prepared xact"
	HolderSlot            HolderKind = "slot xmin"
	HolderSlotCatalog     HolderKind = "slot catalog_xmin"
	HolderStandbyFeedback HolderKind = "standby feedback"
)

// XminHolder is something that stops vacuum removing dead rows newer than its
// xmin: an old transaction or snapshot, a prepared transaction, a replication
// slot, or a standby reporting back with hot_standby_feedback. The one with the
// greatest Age is the answer to "why isn't vacuum cleaning up".
type XminHolder struct {
	Kind HolderKind
	// ID names the holder: the session's pid, the prepared transaction's gid,
	// the slot's name, the standby's application name.
	ID     string
	PID    int // sessions and standbys
	User   string
	Detail string // application and state for a session, database for a prepared transaction
	// Query is the session's current or last statement, shortened.
	Query string
	// Age is how many transactions old the holder's xmin is.
	Age int64
	// Since is when the holder's transaction or snapshot began, if known.
	Since *time.Time
}

// MaintenanceStatus is everything the maintenance view shows.
type MaintenanceStatus struct {
	// Database is the database tusk is connected to; Tables are its tables.
	Database string
	// FreezeMaxAge is the server's autovacuum_freeze_max_age.
	FreezeMaxAge int64
	// SeesAll is false when the role may not see other roles' sessions and
	// progress (not a superuser nor a member of pg_read_all_stats), so jobs and
	// xmin holders may be missing.
	SeesAll   bool
	Jobs      []MaintenanceJob
	Databases []DatabaseAge
	Tables    []TableMaintenance
	// Holders are the oldest xmin holders, oldest first.
	Holders []XminHolder
}

const queryMaintenanceSettings = `
SELECT current_database(),
       current_setting('autovacuum_freeze_max_age')::bigint,
       pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
`

// The four pg_stat_progress_* views have the same columns on Postgres 14
// through 18 for what is read here. For a job of another role the server
// returns NULL for everything past the pid, which is how a hidden job shows.
// A relation OID only names a table in the connected database. An autovacuum
// that runs to prevent wraparound announces it in its activity string; that
// string is written by the server, not translated.
const queryMaintenanceJobs = `
WITH p AS (
    SELECT 'vacuum' AS kind, ''::text AS command, pid, datid, relid, phase,
           heap_blks_scanned AS done, heap_blks_total AS total, index_vacuum_count AS passes
    FROM pg_stat_progress_vacuum
  UNION ALL
    SELECT 'analyze', '', pid, datid, relid, phase, sample_blks_scanned, sample_blks_total, 0
    FROM pg_stat_progress_analyze
  UNION ALL
    SELECT 'create index', command, pid, datid, relid, phase, blocks_done, blocks_total, 0
    FROM pg_stat_progress_create_index
  UNION ALL
    SELECT 'cluster', command, pid, datid, relid, phase, heap_blks_scanned, heap_blks_total, index_rebuild_count
    FROM pg_stat_progress_cluster
)
SELECT p.kind, COALESCE(p.command, ''), p.pid, COALESCE(a.usename, ''), COALESCE(d.datname, ''),
       CASE WHEN d.datname = current_database() THEN COALESCE(p.relid::regclass::text, '') ELSE '' END,
       COALESCE(p.phase, ''), p.done, p.total, COALESCE(p.passes, 0),
       EXTRACT(EPOCH FROM (clock_timestamp() - a.query_start))::float8,
       COALESCE(a.backend_type = 'autovacuum worker', false),
       COALESCE(a.query LIKE '%(to prevent wraparound)', false),
       p.phase IS NULL
FROM p
LEFT JOIN pg_database d ON d.oid = p.datid
LEFT JOIN pg_stat_activity a ON a.pid = p.pid
ORDER BY a.query_start NULLS LAST, p.pid
`

// age(datfrozenxid) is the age in transactions of a database's oldest unfrozen
// XID; template0 is included because autovacuum has to freeze it too.
const queryDatabaseAges = `
SELECT datname, age(datfrozenxid)::bigint
FROM pg_database
ORDER BY age(datfrozenxid) DESC, datname
`

// A table's wraparound clock is the older of its own relfrozenxid and its TOAST
// table's. autovacuum_freeze_max_age can be set per table, but only lower. Every table of the
// connected database is a candidate; the oldest, then the one with the most
// dead tuples, come first, and 100 are returned.
const queryMaintenanceTables = `
SELECT s.schemaname, s.relname, s.n_live_tup, s.n_dead_tup,
       s.last_vacuum, s.last_autovacuum, s.last_analyze, s.last_autoanalyze,
       GREATEST(
           CASE WHEN c.relfrozenxid::text <> '0' THEN age(c.relfrozenxid) ELSE 0 END,
           CASE WHEN t.relfrozenxid::text <> '0' THEN age(t.relfrozenxid) ELSE 0 END
       )::bigint AS xid_age,
       -- A per-table value can only lower the server's limit; autovacuum
       -- ignores a larger one. LEAST skips the NULL when none is set.
       LEAST(
           (SELECT option_value::bigint FROM pg_options_to_table(c.reloptions) WHERE option_name = 'autovacuum_freeze_max_age'),
           current_setting('autovacuum_freeze_max_age')::bigint
       ) AS freeze_max_age
FROM pg_stat_user_tables s
JOIN pg_class c ON c.oid = s.relid
LEFT JOIN pg_class t ON t.oid = c.reltoastrelid
ORDER BY xid_age DESC, s.n_dead_tup DESC, s.schemaname, s.relname
LIMIT 100
`

// backend_xid (a transaction that has written) and backend_xmin (the oldest
// snapshot it uses) both hold the horizon back. Walsenders report a standby's
// feedback and autovacuum workers never hold it, and neither does a VACUUM
// (it is excluded from the horizon), so none of them is a session here.
// Other roles' sessions read NULL without pg_read_all_stats.
const queryXminSessions = `
SELECT a.pid, COALESCE(a.usename, ''), COALESCE(a.application_name, ''), COALESCE(a.datname, ''),
       COALESCE(a.state, ''), COALESCE(a.xact_start, a.query_start), COALESCE(left(a.query, 120), ''),
       GREATEST(age(a.backend_xid), age(a.backend_xmin))::bigint
FROM pg_stat_activity a
WHERE (a.backend_xid IS NOT NULL OR a.backend_xmin IS NOT NULL)
  AND a.pid <> pg_backend_pid()
  -- backend_type is NULL for other roles' sessions without pg_read_all_stats,
  -- while backend_xid/backend_xmin stay visible: keep those rows.
  AND (a.backend_type IS NULL OR a.backend_type NOT IN ('walsender', 'autovacuum worker'))
  AND a.pid NOT IN (SELECT pid FROM pg_stat_progress_vacuum)
ORDER BY 8 DESC
LIMIT 10
`

const queryXminPrepared = `
SELECT p.gid, COALESCE(p.owner::text, ''), COALESCE(p.database::text, ''), p.prepared, age(p.transaction)::bigint
FROM pg_prepared_xacts p
ORDER BY 5 DESC
LIMIT 10
`

// maxHolders is how many xmin holders the status keeps.
const maxHolders = 10

// GetMaintenance reads the maintenance state of the connected database and
// the cluster-wide transaction ID ages.
func (d *DB) GetMaintenance(ctx context.Context) (*MaintenanceStatus, error) {
	var st MaintenanceStatus
	if err := d.pool.QueryRow(ctx, queryMaintenanceSettings).Scan(&st.Database, &st.FreezeMaxAge, &st.SeesAll); err != nil {
		return nil, fmt.Errorf("querying maintenance settings: %w", err)
	}

	var err error
	if st.Jobs, err = d.getMaintenanceJobs(ctx); err != nil {
		return nil, err
	}
	if st.Databases, err = d.getDatabaseAges(ctx); err != nil {
		return nil, err
	}
	if st.Tables, err = d.getMaintenanceTables(ctx); err != nil {
		return nil, err
	}
	if st.Holders, err = d.getXminHolders(ctx); err != nil {
		return nil, err
	}
	return &st, nil
}

func (d *DB) getMaintenanceJobs(ctx context.Context) ([]MaintenanceJob, error) {
	rows, err := d.pool.Query(ctx, queryMaintenanceJobs)
	if err != nil {
		return nil, fmt.Errorf("querying maintenance progress: %w", err)
	}
	defer rows.Close()

	var out []MaintenanceJob
	for rows.Next() {
		var (
			j        MaintenanceJob
			pid      int32
			secs     *float64
			done, tl *int64
		)
		if err := rows.Scan(&j.Kind, &j.Command, &pid, &j.User, &j.Database, &j.Table, &j.Phase,
			&done, &tl, &j.IndexPasses, &secs, &j.Autovacuum, &j.Wraparound, &j.Hidden); err != nil {
			return nil, fmt.Errorf("scanning maintenance progress row: %w", err)
		}
		j.PID = int(pid)
		if !j.Hidden {
			j.BlocksDone, j.BlocksTotal = done, tl
		}
		j.Duration = seconds(secs)
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating maintenance progress rows: %w", err)
	}
	return out, nil
}

func (d *DB) getDatabaseAges(ctx context.Context) ([]DatabaseAge, error) {
	rows, err := d.pool.Query(ctx, queryDatabaseAges)
	if err != nil {
		return nil, fmt.Errorf("querying database ages: %w", err)
	}
	defer rows.Close()

	var out []DatabaseAge
	for rows.Next() {
		var a DatabaseAge
		if err := rows.Scan(&a.Name, &a.XIDAge); err != nil {
			return nil, fmt.Errorf("scanning database age row: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating database age rows: %w", err)
	}
	return out, nil
}

func (d *DB) getMaintenanceTables(ctx context.Context) ([]TableMaintenance, error) {
	rows, err := d.pool.Query(ctx, queryMaintenanceTables)
	if err != nil {
		return nil, fmt.Errorf("querying table maintenance: %w", err)
	}
	defer rows.Close()

	var out []TableMaintenance
	for rows.Next() {
		var t TableMaintenance
		if err := rows.Scan(&t.Schema, &t.Name, &t.Live, &t.Dead,
			&t.LastVacuum, &t.LastAutovacuum, &t.LastAnalyze, &t.LastAutoanalyze,
			&t.XIDAge, &t.FreezeMaxAge); err != nil {
			return nil, fmt.Errorf("scanning table maintenance row: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table maintenance rows: %w", err)
	}
	return out, nil
}

// getXminHolders gathers every kind of xmin holder and returns the oldest.
// Slots and standby feedback come from the replication queries.
func (d *DB) getXminHolders(ctx context.Context) ([]XminHolder, error) {
	var out []XminHolder

	rows, err := d.pool.Query(ctx, queryXminSessions)
	if err != nil {
		return nil, fmt.Errorf("querying sessions holding xmin: %w", err)
	}
	for rows.Next() {
		var (
			h                 XminHolder
			pid               int32
			app, database, st string
			age               *int64
		)
		if err := rows.Scan(&pid, &h.User, &app, &database, &st, &h.Since, &h.Query, &age); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scanning session xmin row: %w", err)
		}
		if age == nil {
			continue
		}
		h.Kind, h.PID, h.ID, h.Age = HolderSession, int(pid), fmt.Sprint(pid), *age
		h.Detail = joinDetail(app, database, st)
		out = append(out, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating session xmin rows: %w", err)
	}

	rows, err = d.pool.Query(ctx, queryXminPrepared)
	if err != nil {
		return nil, fmt.Errorf("querying prepared transactions: %w", err)
	}
	for rows.Next() {
		var (
			h        XminHolder
			database string
			age      *int64
		)
		if err := rows.Scan(&h.ID, &h.User, &database, &h.Since, &age); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scanning prepared transaction row: %w", err)
		}
		if age == nil {
			continue
		}
		h.Kind, h.Detail, h.Age = HolderPrepared, database, *age
		out = append(out, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating prepared transaction rows: %w", err)
	}

	inRecovery, version, err := d.replicationRole(ctx)
	if err != nil {
		return nil, err
	}
	ref := walRef(inRecovery)
	slots, err := d.getSlots(ctx, ref, version)
	if err != nil {
		return nil, err
	}
	for _, s := range slots {
		if s.XminAge != nil {
			out = append(out, XminHolder{Kind: HolderSlot, ID: s.Name, Detail: s.Type, Age: *s.XminAge})
		}
		if s.CatalogXminAge != nil {
			out = append(out, XminHolder{Kind: HolderSlotCatalog, ID: s.Name, Detail: s.Type, Age: *s.CatalogXminAge})
		}
	}
	replicas, err := d.getReplicas(ctx, ref)
	if err != nil {
		return nil, err
	}
	for _, r := range replicas {
		if r.XminAge != nil {
			out = append(out, XminHolder{
				Kind: HolderStandbyFeedback, ID: replicaLabel(r), PID: r.PID, User: r.User,
				Detail: r.ClientAddr, Age: *r.XminAge, Since: r.Start,
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Age > out[j].Age })
	if len(out) > maxHolders {
		out = out[:maxHolders]
	}
	return out, nil
}

func replicaLabel(r ReplicaInfo) string {
	if r.App != "" {
		return r.App
	}
	return fmt.Sprint("pid ", r.PID)
}

func joinDetail(parts ...string) string {
	var out string
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += " "
		}
		out += p
	}
	return out
}
