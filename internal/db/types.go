package db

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

// ResourceBase contains fields shared across all pg_stat_activity-derived resources.
type ResourceBase struct {
	PID          int
	User         string
	App          string
	Database     string
	ClientAddr   string
	State        string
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
	Size  int64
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

// SlowQuery holds a row from pg_stat_statements ordered by total execution time.
type SlowQuery struct {
	QueryID   int64
	Query     string
	Calls     int64
	TotalTime float64
	MeanTime  float64
	Rows      int64
	HitRatio  float64
}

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
	BlockedUser   string
	BlockingUser  string
	BlockedApp    string
	BlockingApp   string
	LockType      string
	Mode          string
	WaitDuration  time.Duration
	BlockedQuery  string
	BlockingQuery string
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
