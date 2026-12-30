package render

import (
	"sort"
	"strconv"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
)

// What the rows of the replication view say and how severe they are. The view
// has three kinds of rows (the walsenders of this server, its slots and, on a
// standby, the standby itself), so there is no single Renderer: each kind has
// a key, its cells and a Level. All of it is pure, so it can be specified
// without a table.

// MiB and GiB are the units the WAL thresholds are counted in.
const (
	MiB = int64(1) << 20
	GiB = int64(1) << 30
)

const (
	// A standby or replica this far behind is worth noticing, and this far
	// behind is in trouble.
	replicaLagWarnBytes = 64 * MiB
	replicaLagCritBytes = 1 * GiB
	replicaLagWarnTime  = 30 * time.Second
	replicaLagCritTime  = 5 * time.Minute

	// An inactive slot keeps its WAL until someone consumes it, so any amount
	// is flagged and a gigabyte is urgent. An active slot is expected to
	// retain a little; it is flagged only once its consumer falls far behind.
	slotInactiveCritBytes = 1 * GiB
	slotActiveWarnBytes   = 1 * GiB
	slotActiveCritBytes   = 10 * GiB
)

// MaxBytes is the largest of several byte counts. One the server did not
// report (nil) counts for nothing, so an unknown lag never raises a level.
func MaxBytes(ns ...*int64) int64 {
	var m int64
	for _, n := range ns {
		if n != nil && *n > m {
			m = *n
		}
	}
	return m
}

// MaxDur is MaxBytes for durations.
func MaxDur(ds ...*time.Duration) time.Duration {
	var m time.Duration
	for _, d := range ds {
		if d != nil && *d > m {
			m = *d
		}
	}
	return m
}

// ReplicaLevel rates a walsender by its state and how far it is behind.
func ReplicaLevel(r client.ReplicaInfo) Level {
	if r.Hidden {
		return LevelOK
	}
	lvl := LevelOK
	if r.State != "" && r.State != "streaming" {
		lvl = LevelWarn // catching up, starting or taking a base backup
	}
	bytes := MaxBytes(r.SentLagBytes, r.WriteLagBytes, r.FlushLagBytes, r.ReplayLagBytes)
	delay := MaxDur(r.WriteLag, r.FlushLag, r.ReplayLag)
	switch {
	case bytes >= replicaLagCritBytes || delay >= replicaLagCritTime:
		return LevelCrit
	case bytes >= replicaLagWarnBytes || delay >= replicaLagWarnTime:
		return max(lvl, LevelWarn)
	}
	return lvl
}

// SlotLevel rates a slot by whether it is about to lose WAL its consumer
// needs, or is holding on to WAL nobody is consuming.
func SlotLevel(s client.ReplicationSlot) Level {
	if s.InvalidationReason != "" || s.WALStatus == "lost" || s.WALStatus == "unreserved" {
		return LevelCrit
	}
	var retained int64
	if s.RetainedBytes != nil {
		retained = *s.RetainedBytes
	}
	if !s.Active {
		switch {
		case retained >= slotInactiveCritBytes:
			return LevelCrit
		case retained > 0:
			return LevelWarn
		}
		return LevelOK
	}
	switch {
	case retained >= slotActiveCritBytes:
		return LevelCrit
	case retained >= slotActiveWarnBytes:
		return LevelWarn
	}
	return LevelOK
}

// StandbyLevel rates a standby: a paused or receiverless standby is not
// applying what the primary sends.
func StandbyLevel(sb client.StandbyStatus) Level {
	switch {
	case sb.Pause == client.ReplayPaused:
		return LevelCrit
	case sb.Pause == client.ReplayPauseRequested, !sb.HasReceiver:
		return LevelWarn
	}
	if sb.GapBytes != nil {
		switch {
		case *sb.GapBytes >= replicaLagCritBytes:
			return LevelCrit
		case *sb.GapBytes >= replicaLagWarnBytes:
			return LevelWarn
		}
	}
	return LevelOK
}

// SortSlots orders slots the way an operator hunts for the disk-filler: the
// slot retaining the most WAL first, slots that retain nothing last, ties by
// name.
func SortSlots(slots []client.ReplicationSlot) []client.ReplicationSlot {
	out := append([]client.ReplicationSlot(nil), slots...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].RetainedBytes, out[j].RetainedBytes
		switch {
		case a != nil && b != nil && *a != *b:
			return *a > *b
		case (a == nil) != (b == nil):
			return a != nil
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// LagBytes formats a WAL byte count; nil (the server reported NULL) is "-",
// never "0 B".
func LagBytes(n *int64) string {
	if n == nil {
		return "-"
	}
	return FormatSize(*n)
}

// LagTime formats a lag interval; nil is "-".
func LagTime(d *time.Duration) string {
	if d == nil {
		return "-"
	}
	return FormatDuration(*d)
}

// ReplayDelayText words a standby's replay delay. The delay is the age of the
// last replayed commit, so it grows without bound while the primary is idle;
// when nothing received is waiting to be applied it is flagged as probably
// that, not as lag.
func ReplayDelayText(sb client.StandbyStatus) string {
	if sb.ReplayDelay == nil {
		return "-"
	}
	text := FormatDuration(*sb.ReplayDelay)
	if sb.GapBytes != nil && *sb.GapBytes == 0 && *sb.ReplayDelay >= idleDelay {
		text += " (idle?)"
	}
	return text
}

// idleDelay is how old the last replayed commit must be before a standby that
// has applied everything it received is assumed to be waiting on an idle primary.
const idleDelay = 10 * time.Second

// ReplayStateText words a standby's replay pause state for the REPLAY column.
// The server's "not paused" reads as running, and a state it did not report
// is a dash, never running.
func ReplayStateText(p client.ReplayPause) string {
	switch p {
	case client.ReplayPaused:
		return "PAUSED"
	case client.ReplayPauseRequested:
		return "pause requested"
	case client.ReplayRunning:
		return "running"
	}
	return "-"
}

// ReplicaName is what identifies a walsender to a person: its application
// name, which a standby sets to its cluster name, else its pid.
func ReplicaName(r client.ReplicaInfo) string {
	if r.App != "" {
		return r.App
	}
	return "pid " + strconv.Itoa(r.PID)
}

// ReplicaKey identifies a walsender's row across refreshes, so the cursor
// follows the walsender when another connects above it.
func ReplicaKey(r client.ReplicaInfo) string { return "replica/" + strconv.Itoa(r.PID) }

// SlotKey identifies a slot's row across refreshes. Slots are sorted by what
// they retain, so a row number does not.
func SlotKey(s client.ReplicationSlot) string { return "slot/" + s.Name }

// StandbyKey is the key of the one row a standby has about itself.
const StandbyKey = "standby"

// ReplicaCells is what a walsender's row says, column by column, and what a
// filter is matched against. A hidden walsender has only the cells that say
// something: the view draws the columns the server withheld as dashes, and a
// filter does not match those.
func ReplicaCells(r client.ReplicaInfo) []string {
	if r.Hidden {
		return []string{ReplicaName(r), strconv.Itoa(r.PID), "hidden", "hidden"}
	}
	return []string{
		ReplicaName(r), strconv.Itoa(r.PID), OrDash(r.ClientAddr), OrDash(r.State), OrDash(r.SyncState),
		LagBytes(r.SentLagBytes), LagBytes(r.WriteLagBytes), LagBytes(r.FlushLagBytes), LagBytes(r.ReplayLagBytes),
		LagTime(r.WriteLag), LagTime(r.FlushLag), LagTime(r.ReplayLag),
	}
}

// SlotCells is what a slot's row says, column by column, and what a filter is
// matched against. An invalidated slot shows why in place of its WAL status.
func SlotCells(s client.ReplicationSlot) []string {
	typ := s.Type
	if s.Temporary {
		typ += " (temp)"
	}
	active := "no"
	if s.Active {
		active = "yes"
		if s.ActivePID > 0 {
			active += " (pid " + strconv.Itoa(s.ActivePID) + ")"
		}
	}
	status := OrDash(s.WALStatus)
	if s.InvalidationReason != "" {
		status = "invalidated: " + s.InvalidationReason
	}
	since := "-"
	if s.InactiveSince != nil {
		since = TimeAgo(s.InactiveSince)
	}
	return []string{s.Name, typ, OrDash(s.Database), active, LagBytes(s.RetainedBytes), status, LagBytes(s.SafeWALSize), since}
}

// StandbyCells is what a standby's row about itself says, column by column,
// and what a filter is matched against. What only the WAL receiver knows (the
// primary, the slot, when it last heard from it) is a dash when no receiver
// runs or the role may not see it; the positions and the replay state are the
// standby's own and are filled in either way.
func StandbyCells(sb client.StandbyStatus) []string {
	name, status, primary, slot, last := "no WAL receiver", "not running", "-", "-", "-"
	switch {
	case sb.ReceiverHidden:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", "hidden"
	case sb.HasReceiver:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", OrDash(sb.Status)
		if sb.SenderHost != "" {
			primary = sb.SenderHost
			if sb.SenderPort > 0 {
				primary += ":" + strconv.Itoa(sb.SenderPort)
			}
		}
		slot = OrDash(sb.SlotName)
		if sb.LastMsgReceipt != nil {
			last = TimeAgo(sb.LastMsgReceipt)
		}
	}
	return []string{
		name, status, primary, slot, OrDash(sb.ReceiveLSN), OrDash(sb.ReplayLSN),
		LagBytes(sb.GapBytes), ReplayDelayText(sb), ReplayStateText(sb.Pause), last,
	}
}
