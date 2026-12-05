package db

import "time"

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
	BlockedUser   string
	BlockingUser  string
	BlockedApp    string
	BlockingApp   string
	LockType      string
	Mode          string
	Relation      string // relation waited on; empty for row and transaction waits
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
