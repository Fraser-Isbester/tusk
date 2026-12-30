package client

import "time"

// BackendID identifies one backend process. Postgres reuses PIDs, so PID alone
// can name a different backend later; (PID, BackendStart) cannot.
type BackendID struct {
	PID          int
	BackendStart time.Time
}

// BackendKey is the comparable form of a BackendID. time.Time is unsafe as a
// map key (location pointer, monotonic reading), and Postgres timestamps are
// microsecond-precision, so the key is the PID plus the start in microseconds.
type BackendKey struct {
	PID        int
	StartMicro int64
}

// Key returns the map-key form of the identity.
func (b BackendID) Key() BackendKey {
	return BackendKey{PID: b.PID, StartMicro: b.BackendStart.UnixMicro()}
}

// Equal reports whether both identify the same backend process.
func (b BackendID) Equal(o BackendID) bool { return b.Key() == o.Key() }

// Scope says how much of a backend's activity a Target is pinned to.
type Scope string

const (
	ScopeBackend     Scope = "backend"     // the session only
	ScopeTransaction Scope = "transaction" // the session's transaction begun at Start
	ScopeQuery       Scope = "query"       // the session's query begun at Start
)

// Target is what a violation was about: a backend and, depending on Scope, the
// transaction or query running on it. Signals are verified against all of it,
// so a newer transaction or query on the same backend is never hit.
type Target struct {
	Backend BackendID
	Scope   Scope
	Start   time.Time // xact_start or query_start; zero for ScopeBackend
	// Guard is checked in the same statement as the signal; see Guard.
	Guard Guard
}

// Guard lists conditions the signal statement itself enforces against the live
// session, so a role or session that changed since the caller last looked is
// still not signaled. It is not part of a target's identity (see Key).
type Guard struct {
	ClientBackendOnly bool // backend_type must be 'client backend'
	NotSuperuser      bool // the session's role must not be rolsuper
	NotReplication    bool // the session's role must not be rolreplication
	// ExpectApp, when set, is the application_name the session had when the
	// caller checked it against protect.apps and protect.self. A session that
	// has changed it since (SET application_name) is refused: the patterns
	// were matched against a name it no longer has. A hidden (NULL) name never
	// matches. A role cannot change for a backend's lifetime, so protect.users
	// needs no signal-time check beyond the pinned backend identity.
	ExpectApp *string
}

// BackendTarget targets the session itself.
func BackendTarget(id BackendID) Target { return Target{Backend: id, Scope: ScopeBackend} }

// TransactionTarget targets one transaction of a session.
func TransactionTarget(id BackendID, xactStart time.Time) Target {
	return Target{Backend: id, Scope: ScopeTransaction, Start: xactStart}
}

// QueryTarget targets one query of a session.
func QueryTarget(id BackendID, queryStart time.Time) Target {
	return Target{Backend: id, Scope: ScopeQuery, Start: queryStart}
}

func unknownTime(t time.Time) bool { return t.IsZero() || t.Unix() == 0 }

// Known reports whether the target can be verified. Postgres hides
// backend_start, xact_start and query_start of other users' sessions from roles
// without pg_read_all_stats; those scan as zero and must never be signaled on.
func (t Target) Known() bool {
	if unknownTime(t.Backend.BackendStart) {
		return false
	}
	return t.Scope == ScopeBackend || !unknownTime(t.Start)
}

// Key returns the comparable form of the target.
func (t Target) Key() TargetKey {
	k := TargetKey{Backend: t.Backend.Key(), Scope: t.Scope}
	if t.Scope != ScopeBackend {
		k.StartMicro = t.Start.UnixMicro()
	}
	return k
}

// TargetKey is the comparable form of a Target.
type TargetKey struct {
	Backend    BackendKey
	Scope      Scope
	StartMicro int64
}

// ResourceBase contains fields shared across all pg_stat_activity-derived resources.
type ResourceBase struct {
	PID          int
	User         string
	App          string
	Database     string
	ClientAddr   string
	State        string
	BackendType  string    // pg_stat_activity.backend_type, e.g. "client backend"
	BackendStart time.Time // when this backend process started — unique with PID
}

// ID returns the backend identity of the session this resource belongs to.
func (r ResourceBase) ID() BackendID {
	return BackendID{PID: r.PID, BackendStart: r.BackendStart}
}

// ServerInfo holds high-level PostgreSQL server metadata.
type ServerInfo struct {
	Version        string
	Uptime         time.Duration
	MaxConnections int
}

// DatabaseStats holds activity counters for a single database.
type DatabaseStats struct {
	XactCommit    int64
	XactRollback  int64
	BlksHit       int64
	BlksRead      int64
	CacheHitRatio float64
}

// Query represents a single in-flight backend from pg_stat_activity.
type Query struct {
	ResourceBase
	Duration      time.Duration
	QueryStart    time.Time // when this query started executing
	WaitEventType string
	WaitEvent     string
	QueryText     string
	Comment       SQLComment
	BlockedBy     int
	QueryID       int64
}

// ConnectionGroup is an aggregated view of connections sharing the same
// user, application, and state.
type ConnectionGroup struct {
	User  string
	App   string
	State string
	Count int
}

// DatabaseInfo describes a single non-template database.
type DatabaseInfo struct {
	Name  string
	Size  int64 // bytes; -1 when the role may not measure it
	Owner string
}

// RoleInfo describes a PostgreSQL role and its key privileges.
type RoleInfo struct {
	Name          string
	IsSuperuser   bool
	CanCreateRole bool
	CanCreateDB   bool
	CanLogin      bool
	ConnLimit     int
}

// TableInfo holds per-table statistics from pg_stat_user_tables.
type TableInfo struct {
	Schema         string
	Name           string
	TotalSize      int64
	LiveTuples     int64
	DeadTuples     int64
	SeqScan        int64
	IdxScan        int64
	LastVacuum     *time.Time
	LastAutoVacuum *time.Time
}

// InsufficientPrivilegeText is what pg_stat_statements shows in place of the
// text of another user's statement when the role lacks pg_read_all_stats.
const InsufficientPrivilegeText = "<insufficient privilege>"

// SlowQuery holds a row from pg_stat_statements ordered by total execution
// time. Times are milliseconds. Query is the full normalized text.
type SlowQuery struct {
	QueryID           int64 // 0 when the server hides or did not assign it
	Query             string
	Database          string
	User              string
	Calls             int64
	TotalTime         float64
	MeanTime          float64
	Rows              int64
	SharedBlksHit     int64
	SharedBlksRead    int64
	SharedBlksDirtied int64
	SharedBlksWritten int64
}

// HitRatio is the shared buffer hit ratio, 0..1; 0 when no blocks were touched.
func (s SlowQuery) HitRatio() float64 {
	total := s.SharedBlksHit + s.SharedBlksRead
	if total == 0 {
		return 0
	}
	return float64(s.SharedBlksHit) / float64(total)
}

// Restricted reports whether the server withheld this statement's text.
func (s SlowQuery) Restricted() bool { return s.Query == InsufficientPrivilegeText }

// Transaction represents an active transaction from pg_stat_activity.
type Transaction struct {
	ResourceBase
	XactStart     time.Time // when this transaction began — unique with PID
	XactDuration  time.Duration
	QueryDuration time.Duration
	QueryText     string
	LockCount     int
}

// Lock describes a blocked lock and the backend blocking it.
type Lock struct {
	BlockedPID    int
	BlockingPID   int
	BlockedStart  time.Time // backend_start of the blocked session
	BlockingStart time.Time // backend_start of the blocking session
	// BlockingXactStart is xact_start of the blocking session's transaction,
	// the one holding the lock; zero when hidden from the monitoring role.
	BlockingXactStart time.Time
	BlockedUser       string
	BlockingUser      string
	BlockedApp        string
	BlockingApp       string
	// pg_stat_activity.backend_type of each side.
	BlockedBackendType  string
	BlockingBackendType string
	LockType            string
	Mode                string
	Relation            string // relation waited on; empty for row and transaction waits
	WaitDuration        time.Duration
	BlockedQuery        string
	BlockingQuery       string
}

// ColumnInfo describes a single column in a table.
type ColumnInfo struct {
	Name      string
	DataType  string
	Nullable  bool
	Default   string
	IsPrimary bool
}

// TableDetail holds detailed information about a single table.
type TableDetail struct {
	Schema         string
	Name           string
	TotalSize      int64
	LiveTuples     int64
	DeadTuples     int64
	SeqScan        int64
	IdxScan        int64
	LastVacuum     *time.Time
	LastAutoVacuum *time.Time
	LastAnalyze    *time.Time
	Columns        []ColumnInfo
	Indexes        []IndexInfo
}

// IndexInfo holds per-index statistics from pg_stat_user_indexes.
type IndexInfo struct {
	Schema    string
	Table     string
	IndexName string
	Scans     int64
	TupRead   int64
	TupFetch  int64
	Size      int64
}

// BlockedID returns the identity of the blocked backend.
func (l Lock) BlockedID() BackendID {
	return BackendID{PID: l.BlockedPID, BackendStart: l.BlockedStart}
}

// BlockingID returns the identity of the blocking backend.
func (l Lock) BlockingID() BackendID {
	return BackendID{PID: l.BlockingPID, BackendStart: l.BlockingStart}
}
