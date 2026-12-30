package render

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
)

// What the rows of the maintenance view say and how severe they are. The view
// has four kinds of rows (running jobs, database ages, xmin holders and
// tables), so there is no single Renderer: each kind has a key, its cells and
// a Level. All of it is pure, so it can be specified without a table.

const (
	// Percent of autovacuum_freeze_max_age, or of the 2^31 wraparound limit,
	// at which an XID age is flagged. Past the freeze max age autovacuum is
	// forced to freeze the table whether or not it is enabled.
	xidWarnPercent = 50.0
	xidCritPercent = 80.0

	// A table with fewer dead tuples than this is not flagged for its dead ratio:
	// a handful on a small table is normal.
	deadMinTuples = 1000
	deadWarnRatio = 0.20 // autovacuum's default vacuum_scale_factor
	deadCritRatio = 0.50

	// How long a transaction has held its horizon back before it is flagged.
	holderWarnAge = time.Hour
	holderCritAge = 24 * time.Hour
)

// XIDLevel rates an XID age by how far along it is toward the freeze limit and
// toward wraparound.
func XIDLevel(freezePct, wrapPct float64) Level {
	switch pct := max(freezePct, wrapPct); {
	case pct >= xidCritPercent:
		return LevelCrit
	case pct >= xidWarnPercent:
		return LevelWarn
	}
	return LevelOK
}

// DeadLevel rates a table's dead tuples: many, and a large share of the table.
func DeadLevel(t client.TableMaintenance) Level {
	if t.Dead < deadMinTuples {
		return LevelOK
	}
	switch r := t.DeadRatio(); {
	case r >= deadCritRatio:
		return LevelCrit
	case r >= deadWarnRatio:
		return LevelWarn
	}
	return LevelOK
}

// TableLevel is the worse of a table's XID and dead-tuple levels.
func TableLevel(t client.TableMaintenance) Level {
	return max(XIDLevel(t.FreezePercent(), t.WraparoundPercent()), DeadLevel(t))
}

// DatabaseLevel rates a database by its XID age. A database has no freeze
// limit of its own, so it is measured against the server's.
func DatabaseLevel(d client.DatabaseAge, freezeMaxAge int64) Level {
	return XIDLevel(d.FreezePercent(freezeMaxAge), d.WraparoundPercent())
}

// HolderLevel rates an xmin holder by the XID age of its horizon and, where it
// has one, how long its transaction has been open.
func HolderLevel(h client.XminHolder, freezeMaxAge int64, now time.Time) Level {
	pct := 0.0
	if freezeMaxAge > 0 {
		pct = float64(h.Age) / float64(freezeMaxAge) * 100
	}
	lvl := XIDLevel(pct, float64(h.Age)/float64(client.WraparoundXIDs)*100)
	if h.Since != nil {
		switch open := now.Sub(*h.Since); {
		case open >= holderCritAge:
			lvl = max(lvl, LevelCrit)
		case open >= holderWarnAge:
			lvl = max(lvl, LevelWarn)
		}
	}
	return lvl
}

// JobLevel flags a vacuum that runs to prevent wraparound: the table is close
// to the limit and the job cannot be canceled by a lock request.
func JobLevel(j client.MaintenanceJob) Level {
	switch {
	case j.Hidden:
		return LevelOK
	case j.Wraparound:
		return LevelCrit
	}
	return LevelOK
}

// FormatCount abbreviates a count: 950, 1.2K, 3.4M, 5.6B.
func FormatCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

// FormatPercent renders a percentage: 12.3%, and from 100 up without the
// decimal, 140%.
func FormatPercent(p float64) string {
	if p >= 100 {
		return fmt.Sprintf("%.0f%%", p)
	}
	return fmt.Sprintf("%.1f%%", p)
}

// FormatRatio renders a fraction as a percentage.
func FormatRatio(r float64) string { return FormatPercent(r * 100) }

// ProgressBar draws pct (0-100) as filled and empty blocks of the given width.
func ProgressBar(pct float64, width int) string {
	n := int(min(max(pct, 0), 100)/100*float64(width) + 0.5)
	return strings.Repeat("█", n) + strings.Repeat("░", width-n)
}

// JobLabel names what a job is: its command, and whether autovacuum started it.
func JobLabel(j client.MaintenanceJob) string {
	switch j.Kind {
	case "vacuum":
		switch {
		case j.Autovacuum && j.Wraparound:
			return "autovacuum (wraparound)"
		case j.Autovacuum:
			return "autovacuum"
		}
		return "vacuum"
	case "analyze":
		if j.Autovacuum {
			return "autoanalyze"
		}
		return "analyze"
	}
	if j.Command != "" {
		return strings.ToLower(j.Command)
	}
	return j.Kind
}

// JobProgress is the progress bar and block counts of a job, "-" when the
// server reports none (a hidden job, or a phase that counts tuples).
func JobProgress(j client.MaintenanceJob) string {
	pct, ok := j.Percent()
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%s %5.1f%%  %s/%s blk", ProgressBar(pct, 10), pct, FormatCount(*j.BlocksDone), FormatCount(*j.BlocksTotal))
}

// LastTime words when a table was last vacuumed or analyzed, and whether by
// autovacuum, given the manual and automatic times.
func LastTime(manual, auto *time.Time, now time.Time) string {
	switch {
	case manual == nil && auto == nil:
		return "never"
	case auto != nil && (manual == nil || auto.After(*manual)):
		return AgoSince(*auto, now) + " (auto)"
	}
	return AgoSince(*manual, now)
}

// AgoSince words how long before now t was. It takes now, where TimeAgo reads
// the clock, so every row of one paint is aged against the same instant. The
// server's clock stamped t, not ours, so t can be ahead of now: that reads as
// 0s ago, never as a negative age.
func AgoSince(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours())/24)
}

// JobKey identifies a running job's row across refreshes.
func JobKey(j client.MaintenanceJob) string { return "job/" + strconv.Itoa(j.PID) }

// DBAgeKey identifies a database's row across refreshes.
func DBAgeKey(d client.DatabaseAge) string { return "db/" + d.Name }

// HolderKey identifies an xmin holder's row across refreshes. The kind is part
// of it: one slot can hold back both an xmin and a catalog_xmin, as two rows.
func HolderKey(h client.XminHolder) string { return "holder/" + string(h.Kind) + "/" + h.ID }

// TableKey identifies a table's row across refreshes, and is how the table
// under the cursor is found again in the data.
func TableKey(t client.TableMaintenance) string { return "table/" + t.Schema + "." + t.Name }

// JobCells is what a running job's row says, column by column, and what a
// filter is matched against. A job the role may not see says hidden for its
// phase and shows no progress: the server withheld them, which is not zero.
func JobCells(j client.MaintenanceJob) []string {
	if j.Hidden {
		return []string{JobLabel(j), strconv.Itoa(j.PID), j.Database, "hidden", "-", "-", DurOrDash(j.Duration), OrDash(j.User)}
	}
	target := j.Database
	if j.Table != "" {
		target = j.Database + "." + j.Table
	}
	return []string{
		JobLabel(j), strconv.Itoa(j.PID), OrDash(target), OrDash(j.Phase), JobProgress(j),
		strconv.FormatInt(j.IndexPasses, 10), DurOrDash(j.Duration), OrDash(j.User),
	}
}

// DurOrDash formats how long a job has been running; nil (the role may not
// see the session) is "-".
func DurOrDash(d *time.Duration) string {
	if d == nil {
		return "-"
	}
	return FormatDuration(*d)
}

// DatabaseCells is what a database's row says, column by column, and what a
// filter is matched against. It takes the whole status for the server's
// freeze limit, and to mark the database whose tables the view lists.
func DatabaseCells(d client.DatabaseAge, st *client.MaintenanceStatus) []string {
	name := d.Name
	if d.Name == st.Database {
		name += " (connected)"
	}
	return []string{name, FormatCount(d.XIDAge), FormatPercent(d.FreezePercent(st.FreezeMaxAge)), FormatPercent(d.WraparoundPercent())}
}

// HolderCells is what an xmin holder's row says, column by column, and what a
// filter is matched against. A session's ID is worded as a pid, and its query
// is put on one line.
func HolderCells(h client.XminHolder, now time.Time) []string {
	openFor := "-"
	if h.Since != nil {
		openFor = FormatDuration(now.Sub(*h.Since))
	}
	id := h.ID
	if h.Kind == client.HolderSession {
		id = "pid " + h.ID
	}
	return []string{string(h.Kind), id, FormatCount(h.Age), openFor, OrDash(h.User), OrDash(h.Detail), OrDash(CollapseSpace(h.Query))}
}

// TableCells is what a table's row says, column by column, and what a filter
// is matched against.
func TableCells(t client.TableMaintenance, now time.Time) []string {
	return []string{
		t.Schema + "." + t.Name, FormatCount(t.Dead), FormatRatio(t.DeadRatio()), FormatCount(t.Live),
		LastTime(t.LastVacuum, t.LastAutovacuum, now), LastTime(t.LastAnalyze, t.LastAutoanalyze, now),
		FormatCount(t.XIDAge), FormatPercent(t.FreezePercent()), FormatPercent(t.WraparoundPercent()),
	}
}
