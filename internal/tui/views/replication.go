package views

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Replication is the replication view: on a primary its connected standbys
// and replication slots, on a standby the WAL receiver and replay position.
// All of it sits in one table, as sections, so the view is an ordinary View.
type Replication struct {
	table      *tview.Table
	db         *db.DB
	fetch      func(context.Context) (*db.ReplicationStatus, error)
	status     fetchStatus
	data       *db.ReplicationStatus
	filterText string
	keys       []string // key of each table row from the last render; "" for rows that are not items
	health     health.Reporter
	mu         sync.Mutex
	ticker     *refresh.Ticker
	clock      refresh.Clock
	done       chan struct{}
}

// NewReplicationView creates the replication view.
func NewReplicationView(database *db.DB, clock refresh.Clock) *Replication {
	v := &Replication{
		table: tview.NewTable().
			SetSelectable(true, false).
			SetSelectedStyle(theme.SelectedStyle),
		db:     database,
		clock:  clock,
		fetch:  database.GetReplication,
		health: health.Discard,
	}
	v.table.SetBackgroundColor(tcell.ColorDefault)
	v.table.SetBorder(true).SetBorderColor(theme.ColorBorder).SetBorderPadding(0, 0, 1, 1)
	return v
}

// Table returns the underlying tview.Table.
func (v *Replication) Table() *tview.Table { return v.table }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Replication) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// SetFetch replaces the data source, for specs that run the view without a
// database. Call it before Start.
func (v *Replication) SetFetch(f func(context.Context) (*db.ReplicationStatus, error)) { v.fetch = f }

// Load replaces the data as a successful fetch would and redraws. Call it on
// the UI goroutine.
func (v *Replication) Load(st *db.ReplicationStatus) {
	v.mu.Lock()
	v.data = st
	v.status.succeeded(time.Now())
	v.mu.Unlock()
	v.render()
}

// ItemCount is the number of standbys, replicas and slots shown in the view.
func (v *Replication) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.data == nil {
		return 0
	}
	n := len(v.data.Replicas) + len(v.data.Slots)
	if v.data.Standby != nil {
		n++
	}
	return n
}

// SetFilter sets the filter text; it matches any column of any row.
func (v *Replication) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// Start begins the background refresh loop.
func (v *Replication) Start(app *tview.Application) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(replicationInterval)
	v.done, v.ticker = done, ticker
	go func() {
		v.refresh()
		app.QueueUpdateDraw(func() { v.render() })
		for {
			select {
			case <-ticker.C:
				v.refresh()
				app.QueueUpdateDraw(func() { v.render() })
			case <-done:
				return
			}
		}
	}()
}

// Stop stops the background refresh loop.
func (v *Replication) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

// replicationInterval is slower than the activity views: replication state
// changes over minutes, and each fetch is four catalog queries.
const replicationInterval = 5 * time.Second

func (v *Replication) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("replication", err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.status.failed(err)
		return
	}
	v.data = data
	v.status.succeeded(time.Now())
}

// selectedKey is the identity of the row under the cursor, "" when none.
func (v *Replication) selectedKey() string {
	row, _ := v.table.GetSelection()
	v.mu.Lock()
	defer v.mu.Unlock()
	return keyAt(v.keys, row)
}

// ---------------------------------------------------------------------------
// Severity and formatting: pure, so they can be specified without a table.
// ---------------------------------------------------------------------------

type level int

const (
	levelOK level = iota
	levelWarn
	levelCrit
)

func (l level) color() tcell.Color {
	switch l {
	case levelCrit:
		return theme.ColorRed
	case levelWarn:
		return theme.ColorYellow
	}
	return theme.ColorFg
}

const (
	mib = int64(1) << 20
	gib = int64(1) << 30

	// A standby or replica this far behind is worth noticing, and this far
	// behind is in trouble.
	replicaLagWarnBytes = 64 * mib
	replicaLagCritBytes = 1 * gib
	replicaLagWarnTime  = 30 * time.Second
	replicaLagCritTime  = 5 * time.Minute

	// An inactive slot keeps its WAL until someone consumes it, so any amount
	// is flagged and a gigabyte is urgent. An active slot is expected to
	// retain a little; it is flagged only once its consumer falls far behind.
	slotInactiveCritBytes = 1 * gib
	slotActiveWarnBytes   = 1 * gib
	slotActiveCritBytes   = 10 * gib
)

func maxBytes(ns ...*int64) int64 {
	var m int64
	for _, n := range ns {
		if n != nil && *n > m {
			m = *n
		}
	}
	return m
}

func maxDur(ds ...*time.Duration) time.Duration {
	var m time.Duration
	for _, d := range ds {
		if d != nil && *d > m {
			m = *d
		}
	}
	return m
}

// replicaLevel rates a walsender by its state and how far it is behind.
func replicaLevel(r db.ReplicaInfo) level {
	if r.Hidden {
		return levelOK
	}
	lvl := levelOK
	if r.State != "" && r.State != "streaming" {
		lvl = levelWarn // catching up, starting or taking a base backup
	}
	bytes := maxBytes(r.SentLagBytes, r.WriteLagBytes, r.FlushLagBytes, r.ReplayLagBytes)
	delay := maxDur(r.WriteLag, r.FlushLag, r.ReplayLag)
	switch {
	case bytes >= replicaLagCritBytes || delay >= replicaLagCritTime:
		return levelCrit
	case bytes >= replicaLagWarnBytes || delay >= replicaLagWarnTime:
		return max(lvl, levelWarn)
	}
	return lvl
}

// slotLevel rates a slot by whether it is about to lose WAL its consumer
// needs, or is holding on to WAL nobody is consuming.
func slotLevel(s db.ReplicationSlot) level {
	if s.InvalidationReason != "" || s.WALStatus == "lost" || s.WALStatus == "unreserved" {
		return levelCrit
	}
	var retained int64
	if s.RetainedBytes != nil {
		retained = *s.RetainedBytes
	}
	if !s.Active {
		switch {
		case retained >= slotInactiveCritBytes:
			return levelCrit
		case retained > 0:
			return levelWarn
		}
		return levelOK
	}
	switch {
	case retained >= slotActiveCritBytes:
		return levelCrit
	case retained >= slotActiveWarnBytes:
		return levelWarn
	}
	return levelOK
}

// standbyLevel rates a standby: a paused or receiverless standby is not
// applying what the primary sends.
func standbyLevel(sb db.StandbyStatus) level {
	switch {
	case sb.Pause == db.ReplayPaused:
		return levelCrit
	case sb.Pause == db.ReplayPauseRequested, !sb.HasReceiver:
		return levelWarn
	}
	if sb.GapBytes != nil {
		switch {
		case *sb.GapBytes >= replicaLagCritBytes:
			return levelCrit
		case *sb.GapBytes >= replicaLagWarnBytes:
			return levelWarn
		}
	}
	return levelOK
}

// sortSlots orders slots the way an operator hunts for the disk-filler: the
// slot retaining the most WAL first, slots that retain nothing last, ties by
// name.
func sortSlots(slots []db.ReplicationSlot) []db.ReplicationSlot {
	out := append([]db.ReplicationSlot(nil), slots...)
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

// lagBytes formats a WAL byte count; nil (the server reported NULL) is "-",
// never "0 B".
func lagBytes(n *int64) string {
	if n == nil {
		return "-"
	}
	return formatSize(*n)
}

// lagTime formats a lag interval; nil is "-".
func lagTime(d *time.Duration) string {
	if d == nil {
		return "-"
	}
	return formatDuration(*d)
}

// replayDelayText words a standby's replay delay. The delay is the age of the
// last replayed commit, so it grows without bound while the primary is idle;
// when nothing received is waiting to be applied it is flagged as probably
// that, not as lag.
func replayDelayText(sb db.StandbyStatus) string {
	if sb.ReplayDelay == nil {
		return "-"
	}
	text := formatDuration(*sb.ReplayDelay)
	if sb.GapBytes != nil && *sb.GapBytes == 0 && *sb.ReplayDelay >= idleDelay {
		text += " (idle?)"
	}
	return text
}

// idleDelay is how old the last replayed commit must be before a standby that
// has applied everything it received is assumed to be waiting on an idle primary.
const idleDelay = 10 * time.Second

func replayStateText(p db.ReplayPause) string {
	switch p {
	case db.ReplayPaused:
		return "PAUSED"
	case db.ReplayPauseRequested:
		return "pause requested"
	case db.ReplayRunning:
		return "running"
	}
	return "-"
}

// replicaName is what identifies a walsender to a person: its application
// name, which a standby sets to its cluster name, else its pid.
func replicaName(r db.ReplicaInfo) string {
	if r.App != "" {
		return r.App
	}
	return "pid " + strconv.Itoa(r.PID)
}

func replicaKey(r db.ReplicaInfo) string  { return "replica/" + strconv.Itoa(r.PID) }
func slotKey(s db.ReplicationSlot) string { return "slot/" + s.Name }

const (
	privilegeHint = "grant pg_monitor or pg_read_all_stats to this role"
	standbyKey    = "standby"
)

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

func (v *Replication) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	prevRow, _ := v.table.GetSelection()
	prevKey := keyAt(v.keys, prevRow)

	v.table.Clear()
	v.status.decorate(v.table)
	s := newSectioned(v.table)

	switch {
	case v.status.err != nil && !v.status.loaded():
		// Nothing has ever loaded: say why, instead of a blank table.
		s.note("Cannot load: "+v.status.problem().Message, theme.ColorRed)
	case v.data == nil:
		// Not fetched yet.
	case v.data.Empty():
		v.renderEmpty(s)
	default:
		v.renderStatus(s, v.data)
	}

	v.keys = s.keys
	reselectKey(v.table, prevRow, prevKey, v.keys)
}

func (v *Replication) renderEmpty(s *sectioned) {
	s.note("No replication configured.", theme.ColorYellow)
	s.note("", theme.ColorFg)
	s.note("This server is a primary with no connected standbys and no replication slots.", colorMuted)
	s.note("To replicate from it, connect a standby (pg_basebackup -R) or create a slot", colorMuted)
	s.note("(pg_create_physical_replication_slot / pg_create_logical_replication_slot).", colorMuted)
}

func (v *Replication) renderStatus(s *sectioned, st *db.ReplicationStatus) {
	f := v.filterText
	shown := 0

	if st.Standby != nil {
		if v.renderStandby(s, *st.Standby, f) {
			shown++
		}
	}

	replicas := make([]db.ReplicaInfo, 0, len(st.Replicas))
	for _, r := range st.Replicas {
		if rowMatches(f, replicaCells(r)...) {
			replicas = append(replicas, r)
		}
	}
	if len(replicas) > 0 || (f == "" && st.Standby == nil) {
		title := "REPLICAS"
		if st.Standby != nil {
			title = "DOWNSTREAM REPLICAS"
		}
		s.title(fmt.Sprintf("%s (%d)  lag: WAL bytes behind this server, then time to confirm", title, len(replicas)))
		if len(replicas) == 0 {
			s.note("No standbys connected.", colorMuted)
		} else {
			s.header("REPLICA", "PID", "CLIENT", "STATE", "SYNC", "SENT", "WRITTEN", "FLUSHED", "REPLAYED", "WRITE LAG", "FLUSH LAG", "REPLAY LAG")
		}
		hidden := 0
		for _, r := range replicas {
			if r.Hidden {
				hidden++
				s.item(replicaKey(r), colorMuted, replicaName(r), strconv.Itoa(r.PID), "hidden", "hidden", "-", "-", "-", "-", "-", "-", "-", "-")
				continue
			}
			s.item(replicaKey(r), replicaLevel(r).color(), replicaCells(r)...)
			shown++
		}
		if hidden > 0 {
			shown += hidden
			s.note(fmt.Sprintf("%d walsender(s) hidden: this role cannot see their details. To see them, %s.", hidden, privilegeHint), colorMuted)
		}
		s.gap()
	}

	slots := make([]db.ReplicationSlot, 0, len(st.Slots))
	for _, sl := range sortSlots(st.Slots) {
		if rowMatches(f, slotCells(sl)...) {
			slots = append(slots, sl)
		}
	}
	if len(slots) > 0 {
		s.title(fmt.Sprintf("REPLICATION SLOTS (%d)  sorted by retained WAL; inactive slots hold WAL until consumed", len(slots)))
		s.header("SLOT", "TYPE", "DB", "ACTIVE", "RETAINED WAL", "WAL STATUS", "SAFE WAL", "INACTIVE SINCE")
		for _, sl := range slots {
			s.item(slotKey(sl), slotLevel(sl).color(), slotCells(sl)...)
			shown++
		}
		s.gap()
	}

	if shown == 0 && f != "" {
		s.note("No rows match the filter.", colorMuted)
	}
}

func replicaCells(r db.ReplicaInfo) []string {
	if r.Hidden {
		return []string{replicaName(r), strconv.Itoa(r.PID), "hidden", "hidden"}
	}
	return []string{
		replicaName(r), strconv.Itoa(r.PID), orDash(r.ClientAddr), orDash(r.State), orDash(r.SyncState),
		lagBytes(r.SentLagBytes), lagBytes(r.WriteLagBytes), lagBytes(r.FlushLagBytes), lagBytes(r.ReplayLagBytes),
		lagTime(r.WriteLag), lagTime(r.FlushLag), lagTime(r.ReplayLag),
	}
}

func slotCells(s db.ReplicationSlot) []string {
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
	status := orDash(s.WALStatus)
	if s.InvalidationReason != "" {
		status = "invalidated: " + s.InvalidationReason
	}
	since := "-"
	if s.InactiveSince != nil {
		since = timeAgo(s.InactiveSince)
	}
	return []string{s.Name, typ, orDash(s.Database), active, lagBytes(s.RetainedBytes), status, lagBytes(s.SafeWALSize), since}
}

// renderStandby draws the standby section and reports whether it is shown
// (a filter can hide it).
func (v *Replication) renderStandby(s *sectioned, sb db.StandbyStatus, filter string) bool {
	cells := standbyCells(sb)
	if !rowMatches(filter, cells...) {
		return false
	}
	s.title("STANDBY  this server is in recovery")
	s.header("WAL RECEIVER", "STATUS", "PRIMARY", "SLOT", "RECEIVED", "REPLAYED", "GAP", "REPLAY DELAY", "REPLAY", "LAST MSG")
	color := standbyLevel(sb).color()
	if sb.ReceiverHidden {
		color = colorMuted
	}
	s.item(standbyKey, color, cells...)
	switch {
	case !sb.HasReceiver:
		s.note("No WAL receiver is running: this standby replays from an archive, or cannot reach its primary.", theme.ColorYellow)
	case sb.ReceiverHidden:
		s.note("WAL receiver details are hidden: this role cannot see them. To see them, "+privilegeHint+".", colorMuted)
	}
	s.note("GAP is WAL received but not yet replayed. REPLAY DELAY is the age of the last replayed commit and keeps", colorMuted)
	s.note("growing while the primary is idle; read it with GAP. Positions are this standby's, never the primary's.", colorMuted)
	s.gap()
	return true
}

func standbyCells(sb db.StandbyStatus) []string {
	name, status, primary, slot, last := "no WAL receiver", "not running", "-", "-", "-"
	switch {
	case sb.ReceiverHidden:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", "hidden"
	case sb.HasReceiver:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", orDash(sb.Status)
		if sb.SenderHost != "" {
			primary = sb.SenderHost
			if sb.SenderPort > 0 {
				primary += ":" + strconv.Itoa(sb.SenderPort)
			}
		}
		slot = orDash(sb.SlotName)
		if sb.LastMsgReceipt != nil {
			last = timeAgo(sb.LastMsgReceipt)
		}
	}
	return []string{
		name, status, primary, slot, orDash(sb.ReceiveLSN), orDash(sb.ReplayLSN),
		lagBytes(sb.GapBytes), replayDelayText(sb), replayStateText(sb.Pause), last,
	}
}
