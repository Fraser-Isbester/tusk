package view

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Replication is the replication view: on a primary its connected standbys
// and replication slots, on a standby the WAL receiver and replay position.
// Each kind of row has a pane of its own; Tab moves between them.
type Replication struct {
	stack      *paneStack
	standby    *pane
	replicas   *pane
	slots      *pane
	db         client.Source
	fetch      func(context.Context) (*client.ReplicationStatus, error)
	status     fetchStatus
	data       *client.ReplicationStatus
	filterText string
	health     health.Reporter
	mu         sync.Mutex
	ticker     *watch.Ticker
	clock      watch.Clock
	done       chan struct{}
}

// NewReplicationView creates the replication view.
func NewReplicationView(database client.Source, clock watch.Clock) *Replication {
	v := &Replication{
		standby:  newPane(),
		replicas: newPane(),
		slots:    newPane(),
		db:       database,
		clock:    clock,
		fetch:    database.GetReplication,
		health:   health.Discard,
	}
	v.stack = newPaneStack(v.replicas, v.standby, v.slots)
	return v
}

// Table returns the table of the pane that has the cursor.
func (v *Replication) Table() *tview.Table { return v.stack.current().t }

// Primitive is what the app puts on the page: all the panes.
func (v *Replication) Primitive() tview.Primitive { return v.stack.root }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Replication) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// SetFetch replaces the data source, for specs that run the view without a
// database. Call it before Start.
func (v *Replication) SetFetch(f func(context.Context) (*client.ReplicationStatus, error)) {
	v.fetch = f
}

// Load replaces the data as a successful fetch would and redraws. Call it on
// the UI goroutine.
func (v *Replication) Load(st *client.ReplicationStatus) {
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
func (v *Replication) Start(app UI) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(replicationInterval)
	v.done, v.ticker = done, ticker
	v.stack.app.Store(&app)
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
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stack.current().selectedKey()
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
func replicaLevel(r client.ReplicaInfo) level {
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
func slotLevel(s client.ReplicationSlot) level {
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
func standbyLevel(sb client.StandbyStatus) level {
	switch {
	case sb.Pause == client.ReplayPaused:
		return levelCrit
	case sb.Pause == client.ReplayPauseRequested, !sb.HasReceiver:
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
func sortSlots(slots []client.ReplicationSlot) []client.ReplicationSlot {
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

// lagBytes formats a WAL byte count; nil (the server reported NULL) is "-",
// never "0 B".
func lagBytes(n *int64) string {
	if n == nil {
		return "-"
	}
	return render.FormatSize(*n)
}

// lagTime formats a lag interval; nil is "-".
func lagTime(d *time.Duration) string {
	if d == nil {
		return "-"
	}
	return render.FormatDuration(*d)
}

// replayDelayText words a standby's replay delay. The delay is the age of the
// last replayed commit, so it grows without bound while the primary is idle;
// when nothing received is waiting to be applied it is flagged as probably
// that, not as lag.
func replayDelayText(sb client.StandbyStatus) string {
	if sb.ReplayDelay == nil {
		return "-"
	}
	text := render.FormatDuration(*sb.ReplayDelay)
	if sb.GapBytes != nil && *sb.GapBytes == 0 && *sb.ReplayDelay >= idleDelay {
		text += " (idle?)"
	}
	return text
}

// idleDelay is how old the last replayed commit must be before a standby that
// has applied everything it received is assumed to be waiting on an idle primary.
const idleDelay = 10 * time.Second

func replayStateText(p client.ReplayPause) string {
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

// replicaName is what identifies a walsender to a person: its application
// name, which a standby sets to its cluster name, else its pid.
func replicaName(r client.ReplicaInfo) string {
	if r.App != "" {
		return r.App
	}
	return "pid " + strconv.Itoa(r.PID)
}

func replicaKey(r client.ReplicaInfo) string  { return "replica/" + strconv.Itoa(r.PID) }
func slotKey(s client.ReplicationSlot) string { return "slot/" + s.Name }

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

	switch {
	case v.status.err != nil && !v.status.loaded():
		// Nothing has ever loaded: say why, instead of a blank table.
		v.renderMessage("REPLICATION", "Cannot load: "+v.status.problem().Message, theme.ColorRed)
	case v.data == nil:
		v.renderMessage("REPLICATION", "", render.ColorMuted) // not fetched yet
	case v.data.Empty():
		v.renderEmpty()
	default:
		v.renderStatus(v.data)
	}
}

// renderMessage shows text alone, in the replicas pane.
func (v *Replication) renderMessage(title, text string, color tcell.Color) {
	row, key := v.replicas.reset(&v.status, title)
	if text != "" {
		v.replicas.message(text, color)
	}
	v.replicas.end(row, key)
	v.stack.show(v.replicas)
}

func (v *Replication) renderEmpty() {
	row, key := v.replicas.reset(&v.status, "REPLICATION")
	v.replicas.message("No replication configured.", theme.ColorYellow)
	v.replicas.message("", render.ColorMuted)
	v.replicas.message("This server is a primary with no connected standbys and no replication slots.", render.ColorMuted)
	v.replicas.message("To replicate from it, connect a standby (pg_basebackup -R) or create a slot", render.ColorMuted)
	v.replicas.message("(pg_create_physical_replication_slot / pg_create_logical_replication_slot).", render.ColorMuted)
	v.replicas.end(row, key)
	v.stack.show(v.replicas)
}

func (v *Replication) renderStatus(st *client.ReplicationStatus) {
	f := v.filterText
	var visible []*pane

	if st.Standby != nil {
		if v.renderStandby(*st.Standby, f) {
			visible = append(visible, v.standby)
		}
	}

	replicas := make([]client.ReplicaInfo, 0, len(st.Replicas))
	for _, r := range st.Replicas {
		if rowMatches(f, replicaCells(r)...) {
			replicas = append(replicas, r)
		}
	}
	// A primary always shows its replicas pane, even empty, so the cursor has
	// a home; a standby shows it only when something cascades from it.
	if len(replicas) > 0 || (f == "" && st.Standby == nil) {
		v.renderReplicas(replicas, st.Standby != nil)
		visible = append(visible, v.replicas)
	}

	slots := make([]client.ReplicationSlot, 0, len(st.Slots))
	for _, sl := range sortSlots(st.Slots) {
		if rowMatches(f, slotCells(sl)...) {
			slots = append(slots, sl)
		}
	}
	if len(slots) > 0 {
		v.renderSlots(slots)
		visible = append(visible, v.slots)
	}

	if len(visible) == 0 {
		v.renderMessage("REPLICATION", "No rows match the filter.", render.ColorMuted)
		return
	}
	v.stack.show(visible...)
}

func (v *Replication) renderReplicas(replicas []client.ReplicaInfo, cascaded bool) {
	title := fmt.Sprintf("REPLICAS (%d)", len(replicas))
	if cascaded {
		title = fmt.Sprintf("DOWNSTREAM REPLICAS (%d)", len(replicas))
	}
	p := v.replicas
	if len(replicas) == 0 {
		row, key := p.reset(&v.status, title)
		p.message("No standbys connected.", render.ColorMuted)
		p.end(row, key)
		return
	}
	row, key := p.reset(&v.status, title, "REPLICA", "PID", "CLIENT", "STATE", "SYNC", "SENT", "WRITTEN", "FLUSHED", "REPLAYED", "WRITE LAG", "FLUSH LAG", "REPLAY LAG")
	hidden := 0
	for _, r := range replicas {
		if r.Hidden {
			hidden++
			p.item(replicaKey(r), render.ColorMuted, replicaName(r), strconv.Itoa(r.PID), "hidden", "hidden", "-", "-", "-", "-", "-", "-", "-", "-")
			continue
		}
		p.item(replicaKey(r), replicaLevel(r).color(), replicaCells(r)...)
	}
	if hidden > 0 {
		p.note(fmt.Sprintf("%d walsender(s) hidden: this role cannot see their details. To see them, %s.", hidden, privilegeHint), render.ColorMuted)
	}
	p.note("SENT..REPLAYED: WAL bytes behind this server. LAG columns: time the replica took to confirm recent WAL.", render.ColorMuted)
	p.end(row, key)
}

func (v *Replication) renderSlots(slots []client.ReplicationSlot) {
	p := v.slots
	row, key := p.reset(&v.status, fmt.Sprintf("REPLICATION SLOTS (%d)", len(slots)),
		"SLOT", "TYPE", "DB", "ACTIVE", "RETAINED WAL", "WAL STATUS", "SAFE WAL", "INACTIVE SINCE")
	for _, sl := range slots {
		p.item(slotKey(sl), slotLevel(sl).color(), slotCells(sl)...)
	}
	p.note("Sorted by retained WAL. An inactive slot keeps its WAL on disk until a consumer reads it.", render.ColorMuted)
	p.end(row, key)
}

func replicaCells(r client.ReplicaInfo) []string {
	if r.Hidden {
		return []string{replicaName(r), strconv.Itoa(r.PID), "hidden", "hidden"}
	}
	return []string{
		replicaName(r), strconv.Itoa(r.PID), render.OrDash(r.ClientAddr), render.OrDash(r.State), render.OrDash(r.SyncState),
		lagBytes(r.SentLagBytes), lagBytes(r.WriteLagBytes), lagBytes(r.FlushLagBytes), lagBytes(r.ReplayLagBytes),
		lagTime(r.WriteLag), lagTime(r.FlushLag), lagTime(r.ReplayLag),
	}
}

func slotCells(s client.ReplicationSlot) []string {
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
	status := render.OrDash(s.WALStatus)
	if s.InvalidationReason != "" {
		status = "invalidated: " + s.InvalidationReason
	}
	since := "-"
	if s.InactiveSince != nil {
		since = render.TimeAgo(s.InactiveSince)
	}
	return []string{s.Name, typ, render.OrDash(s.Database), active, lagBytes(s.RetainedBytes), status, lagBytes(s.SafeWALSize), since}
}

// renderStandby fills the standby pane and reports whether it is shown (a
// filter can hide it).
func (v *Replication) renderStandby(sb client.StandbyStatus, filter string) bool {
	cells := standbyCells(sb)
	if !rowMatches(filter, cells...) {
		return false
	}
	p := v.standby
	row, key := p.reset(&v.status, "STANDBY (this server is in recovery)",
		"WAL RECEIVER", "STATUS", "PRIMARY", "SLOT", "RECEIVED", "REPLAYED", "GAP", "REPLAY DELAY", "REPLAY", "LAST MSG")
	color := standbyLevel(sb).color()
	if sb.ReceiverHidden {
		color = render.ColorMuted
	}
	p.item(standbyKey, color, cells...)
	switch {
	case !sb.HasReceiver:
		p.note("No WAL receiver is running: this standby replays from an archive, or cannot reach its primary.", theme.ColorYellow)
	case sb.ReceiverHidden:
		p.note("WAL receiver details are hidden: this role cannot see them. To see them, "+privilegeHint+".", render.ColorMuted)
	}
	p.note("GAP is WAL received but not yet replayed. REPLAY DELAY is the age of the last replayed commit and keeps growing", render.ColorMuted)
	p.note("while the primary is idle, so read it with GAP. Positions are this standby's own, never the primary's.", render.ColorMuted)
	p.end(row, key)
	return true
}

func standbyCells(sb client.StandbyStatus) []string {
	name, status, primary, slot, last := "no WAL receiver", "not running", "-", "-", "-"
	switch {
	case sb.ReceiverHidden:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", "hidden"
	case sb.HasReceiver:
		name, status = "WAL receiver (pid "+strconv.Itoa(sb.ReceiverPID)+")", render.OrDash(sb.Status)
		if sb.SenderHost != "" {
			primary = sb.SenderHost
			if sb.SenderPort > 0 {
				primary += ":" + strconv.Itoa(sb.SenderPort)
			}
		}
		slot = render.OrDash(sb.SlotName)
		if sb.LastMsgReceipt != nil {
			last = render.TimeAgo(sb.LastMsgReceipt)
		}
	}
	return []string{
		name, status, primary, slot, render.OrDash(sb.ReceiveLSN), render.OrDash(sb.ReplayLSN),
		lagBytes(sb.GapBytes), replayDelayText(sb), replayStateText(sb.Pause), last,
	}
}
