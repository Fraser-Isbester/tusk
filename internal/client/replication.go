package client

import (
	"context"
	"fmt"
	"time"
)

// Replication state of one server, read for the replication view.

// ReplicaInfo is one walsender: a standby (or other WAL consumer) streaming
// from this server. Lag fields are nil when the server reports NULL, which
// is how a walsender that has not sent, written, flushed or replayed anything
// yet (or is idle) looks; they are never zero-filled.
type ReplicaInfo struct {
	PID        int
	User       string
	App        string
	ClientAddr string // empty for a unix-socket connection
	State      string // startup, catchup, streaming, backup, stopping
	SyncState  string // async, potential, sync, quorum
	Start      *time.Time

	// Hidden is set when the server withheld this walsender's details: a role
	// without pg_read_all_stats (pg_monitor) sees only the pid of walsenders
	// that belong to other roles. Every other field is then empty.
	Hidden bool

	// *LagBytes are the server's WAL position minus what the replica has
	// sent / written / flushed / replayed (pg_wal_lsn_diff).
	SentLagBytes   *int64
	WriteLagBytes  *int64
	FlushLagBytes  *int64
	ReplayLagBytes *int64

	// WriteLag, FlushLag and ReplayLag are the time the replica took to
	// confirm a recent WAL position (pg_stat_replication.*_lag).
	WriteLag  *time.Duration
	FlushLag  *time.Duration
	ReplayLag *time.Duration

	// XminAge is how many transactions old the xmin this standby reports back
	// with hot_standby_feedback is; nil without feedback. It holds back vacuum
	// on this server like an old transaction would.
	XminAge *int64
}

// ReplicationSlot is a row of pg_replication_slots.
type ReplicationSlot struct {
	Name     string
	Type     string // physical or logical
	Plugin   string // logical slots only
	Database string // logical slots only
	// Temporary slots vanish with their session.
	Temporary bool
	Active    bool
	ActivePID int // 0 when inactive

	// RetainedBytes is how much WAL the slot keeps the server from recycling:
	// the server's WAL position minus restart_lsn. Nil when the slot has no
	// restart_lsn (it reserved nothing yet, or was invalidated).
	RetainedBytes *int64
	// WALStatus is reserved, extended, unreserved or lost; empty when the slot
	// retains nothing.
	WALStatus string
	// SafeWALSize is how many more bytes can be written before the slot is
	// at risk of being lost. Nil when max_slot_wal_keep_size is -1.
	SafeWALSize *int64

	// InactiveSince and InvalidationReason exist from Postgres 17; they stay
	// nil/empty on older servers.
	InactiveSince      *time.Time
	InvalidationReason string

	// XminAge and CatalogXminAge are how many transactions old the xmin and
	// catalog_xmin the slot holds back are; nil when it holds none. They keep
	// vacuum from removing rows (or catalog rows, for logical slots) newer than them.
	XminAge        *int64
	CatalogXminAge *int64
}

// ReplayPause is a standby's recovery pause state
// (pg_get_wal_replay_pause_state).
type ReplayPause string

const (
	ReplayRunning        ReplayPause = "not paused"
	ReplayPauseRequested ReplayPause = "pause requested"
	ReplayPaused         ReplayPause = "paused"
)

// StandbyStatus is what a server in recovery reports about itself.
type StandbyStatus struct {
	// HasReceiver is false when no WAL receiver process runs: the standby
	// replays from an archive, or its connection to the primary is down.
	HasReceiver bool
	// ReceiverHidden is set when the receiver runs but the role may not see its
	// details (needs pg_read_all_stats).
	ReceiverHidden bool
	ReceiverPID    int
	Status         string // streaming, starting, stopping, ...
	SenderHost     string
	SenderPort     int
	SlotName       string
	// LastMsgReceipt is when the receiver last heard from the sender.
	LastMsgReceipt *time.Time

	ReceiveLSN string // pg_last_wal_receive_lsn, empty when nothing received
	ReplayLSN  string // pg_last_wal_replay_lsn
	// GapBytes is received minus replayed WAL: what is waiting to be applied.
	GapBytes *int64
	// ReplayDelay is now() minus the commit time of the last replayed
	// transaction. It keeps growing while the primary is idle, so on its own
	// it does not mean the standby is behind. Nil when nothing was replayed.
	ReplayDelay *time.Duration
	Pause       ReplayPause
}

// Paused reports whether replay is paused or a pause was requested.
func (s StandbyStatus) Paused() bool { return s.Pause != "" && s.Pause != ReplayRunning }

// ReplicationStatus is everything the replication view shows.
type ReplicationStatus struct {
	InRecovery bool
	// Replicas are the walsenders connected to this server: its standbys, or
	// on a standby its cascaded downstream standbys.
	Replicas []ReplicaInfo
	Slots    []ReplicationSlot
	// Standby is set exactly when InRecovery is.
	Standby *StandbyStatus
}

// Empty reports that nothing replicates from or into this server: not a
// standby, no walsender connected, no slot defined.
func (s *ReplicationStatus) Empty() bool {
	return !s.InRecovery && len(s.Replicas) == 0 && len(s.Slots) == 0
}

// The WAL position lag is measured against differs by role. A primary has
// pg_current_wal_lsn(), which raises an error during recovery; a standby
// measures what it sends on (or retains for) its own downstream consumers
// against the WAL it has received.
const (
	primaryWALRef = "pg_current_wal_lsn()"
	standbyWALRef = "pg_last_wal_receive_lsn()"
)

// server_version_num is read in the same statement as the recovery flag, on
// every fetch: a pool outlives a pg_upgrade, so a cached value could be stale.
const queryReplicationRole = `
SELECT pg_is_in_recovery(), current_setting('server_version_num')::int
`

// pg_stat_replication has the same columns on Postgres 14 through 18. A role
// without pg_read_all_stats gets only the pid for other roles' walsenders, so
// state (never NULL for a visible walsender) marks the hidden ones; every
// lag then reads NULL and stays NULL rather than turning into zero.
const replicasSQL = `
SELECT r.pid,
       COALESCE(r.usename, ''), COALESCE(r.application_name, ''), COALESCE(host(r.client_addr), ''),
       COALESCE(r.state, ''), COALESCE(r.sync_state, ''), r.backend_start,
       r.state IS NULL,
       pg_wal_lsn_diff(%[1]s, r.sent_lsn)::bigint,
       pg_wal_lsn_diff(%[1]s, r.write_lsn)::bigint,
       pg_wal_lsn_diff(%[1]s, r.flush_lsn)::bigint,
       pg_wal_lsn_diff(%[1]s, r.replay_lsn)::bigint,
       EXTRACT(EPOCH FROM r.write_lag)::float8,
       EXTRACT(EPOCH FROM r.flush_lag)::float8,
       EXTRACT(EPOCH FROM r.replay_lag)::float8,
       age(r.backend_xmin)::bigint
FROM pg_stat_replication r
ORDER BY COALESCE(r.application_name, ''), r.pid
`

// pg_replication_slots: wal_status and safe_wal_size exist on every supported
// version (13+); inactive_since and invalidation_reason from 17.
const slotsSQL = `
SELECT slot_name, slot_type, plugin, database, temporary, active, active_pid,
       retained, wal_status, safe_wal_size, xmin_age, catalog_xmin_age, inactive_since, invalidation_reason
FROM (
    SELECT s.slot_name, s.slot_type, COALESCE(s.plugin, '') AS plugin, COALESCE(s.database, '') AS database,
           s.temporary, s.active, COALESCE(s.active_pid, 0) AS active_pid,
           pg_wal_lsn_diff(%[1]s, s.restart_lsn)::bigint AS retained,
           COALESCE(s.wal_status, '') AS wal_status, s.safe_wal_size::bigint AS safe_wal_size,
           age(s.xmin)::bigint AS xmin_age, age(s.catalog_xmin)::bigint AS catalog_xmin_age,
           %[2]s
    FROM pg_replication_slots s
) slots
ORDER BY retained DESC NULLS LAST, slot_name
`

const (
	slotColumnsV17 = `s.inactive_since, COALESCE(s.invalidation_reason, '') AS invalidation_reason`
	slotColumnsOld = `NULL::timestamptz AS inactive_since, ''::text AS invalidation_reason`
)

// pg_stat_wal_receiver is empty unless a receiver runs, and shows a role
// without pg_read_all_stats only the pid (status is then NULL).
const standbySQL = `
SELECT pg_get_wal_replay_pause_state(),
       COALESCE(pg_last_wal_receive_lsn()::text, ''), COALESCE(pg_last_wal_replay_lsn()::text, ''),
       pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())::bigint,
       EXTRACT(EPOCH FROM (now() - pg_last_xact_replay_timestamp()))::float8,
       r.pid, r.status, COALESCE(r.sender_host, ''), COALESCE(r.sender_port, 0),
       COALESCE(r.slot_name, ''), r.last_msg_receipt_time
FROM (SELECT 1) one
LEFT JOIN pg_stat_wal_receiver r ON true
`

// GetReplication reads the server's replication state. On a primary that is
// its walsenders and slots; on a standby the receiver, replay position and
// pause state, plus any cascaded walsenders and slots.
func (d *DB) GetReplication(ctx context.Context) (*ReplicationStatus, error) {
	var st ReplicationStatus
	inRecovery, version, err := d.replicationRole(ctx)
	if err != nil {
		return nil, err
	}
	st.InRecovery = inRecovery
	ref := walRef(inRecovery)

	replicas, err := d.getReplicas(ctx, ref)
	if err != nil {
		return nil, err
	}
	st.Replicas = replicas
	slots, err := d.getSlots(ctx, ref, version)
	if err != nil {
		return nil, err
	}
	st.Slots = slots

	if st.InRecovery {
		sb, err := d.getStandby(ctx)
		if err != nil {
			return nil, err
		}
		st.Standby = sb
	}
	return &st, nil
}

// GetReplicationSlots returns every replication slot, the one retaining the
// most WAL first.
func (d *DB) GetReplicationSlots(ctx context.Context) ([]ReplicationSlot, error) {
	inRecovery, version, err := d.replicationRole(ctx)
	if err != nil {
		return nil, err
	}
	return d.getSlots(ctx, walRef(inRecovery), version)
}

// replicationRole reports whether the server is in recovery and its
// server_version_num.
func (d *DB) replicationRole(ctx context.Context) (inRecovery bool, version int, err error) {
	if err := d.pool.QueryRow(ctx, queryReplicationRole).Scan(&inRecovery, &version); err != nil {
		return false, 0, fmt.Errorf("querying replication role: %w", err)
	}
	return inRecovery, version, nil
}

// walRef is the WAL position lag is measured against.
func walRef(inRecovery bool) string {
	if inRecovery {
		return standbyWALRef
	}
	return primaryWALRef
}

func (d *DB) getReplicas(ctx context.Context, ref string) ([]ReplicaInfo, error) {
	rows, err := d.pool.Query(ctx, fmt.Sprintf(replicasSQL, ref))
	if err != nil {
		return nil, fmt.Errorf("querying replicas: %w", err)
	}
	defer rows.Close()

	var out []ReplicaInfo
	for rows.Next() {
		var (
			r                 ReplicaInfo
			wl, fl, rl        *float64
			pid               *int32
			sent, wr, fs, rpl *int64
		)
		if err := rows.Scan(&pid, &r.User, &r.App, &r.ClientAddr, &r.State, &r.SyncState, &r.Start,
			&r.Hidden, &sent, &wr, &fs, &rpl, &wl, &fl, &rl, &r.XminAge); err != nil {
			return nil, fmt.Errorf("scanning replica row: %w", err)
		}
		if pid != nil {
			r.PID = int(*pid)
		}
		r.SentLagBytes, r.WriteLagBytes, r.FlushLagBytes, r.ReplayLagBytes = clampBytes(sent), clampBytes(wr), clampBytes(fs), clampBytes(rpl)
		r.WriteLag, r.FlushLag, r.ReplayLag = seconds(wl), seconds(fl), seconds(rl)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating replica rows: %w", err)
	}
	return out, nil
}

func (d *DB) getSlots(ctx context.Context, ref string, version int) ([]ReplicationSlot, error) {
	cols := slotColumnsOld
	if version >= 170000 {
		cols = slotColumnsV17
	}
	rows, err := d.pool.Query(ctx, fmt.Sprintf(slotsSQL, ref, cols))
	if err != nil {
		return nil, fmt.Errorf("querying replication slots: %w", err)
	}
	defer rows.Close()

	var out []ReplicationSlot
	for rows.Next() {
		var (
			s       ReplicationSlot
			pid     int32
			retain  *int64
			safe    *int64
			inactAt *time.Time
		)
		if err := rows.Scan(&s.Name, &s.Type, &s.Plugin, &s.Database, &s.Temporary, &s.Active, &pid,
			&retain, &s.WALStatus, &safe, &s.XminAge, &s.CatalogXminAge, &inactAt, &s.InvalidationReason); err != nil {
			return nil, fmt.Errorf("scanning replication slot row: %w", err)
		}
		s.ActivePID = int(pid)
		s.RetainedBytes = clampBytes(retain)
		s.SafeWALSize = safe
		s.InactiveSince = inactAt
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating replication slot rows: %w", err)
	}
	return out, nil
}

func (d *DB) getStandby(ctx context.Context) (*StandbyStatus, error) {
	var (
		sb      StandbyStatus
		pause   string
		gap     *int64
		delay   *float64
		pid     *int32
		status  *string
		port    int32
		receipt *time.Time
	)
	if err := d.pool.QueryRow(ctx, standbySQL).Scan(&pause, &sb.ReceiveLSN, &sb.ReplayLSN, &gap, &delay,
		&pid, &status, &sb.SenderHost, &port, &sb.SlotName, &receipt); err != nil {
		return nil, fmt.Errorf("querying standby status: %w", err)
	}
	sb.Pause = ReplayPause(pause)
	sb.GapBytes = clampBytes(gap)
	sb.ReplayDelay = seconds(delay)
	if pid != nil {
		sb.HasReceiver = true
		sb.ReceiverPID = int(*pid)
		sb.ReceiverHidden = status == nil
		if status != nil {
			sb.Status = *status
		}
		sb.SenderPort = int(port)
		sb.LastMsgReceipt = receipt
	}
	return &sb, nil
}

// clampBytes turns a negative difference (a clock of positions read at
// slightly different moments) into zero, and keeps NULL as nil.
func clampBytes(n *int64) *int64 {
	if n != nil && *n < 0 {
		z := int64(0)
		return &z
	}
	return n
}

// seconds converts an interval read as float seconds; NULL stays nil and a
// negative value (clock skew between primary and standby) reads as zero.
func seconds(s *float64) *time.Duration {
	if s == nil {
		return nil
	}
	d := time.Duration(*s * float64(time.Second))
	if d < 0 {
		d = 0
	}
	return &d
}
