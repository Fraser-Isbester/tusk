package view

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Replication is the replication view: on a primary its connected standbys
// and replication slots, on a standby the WAL receiver and replay position.
// Each kind of row has a pane of its own; Tab moves between them.
//
// It is not a Browser, because it lays one status object out over several
// tables, but it has the same seams: dao.Replication reads the status,
// package render says what each row shows and how severe it is, and the view
// decides which panes there are and paints them.
type Replication struct {
	stack      *paneStack
	standby    *pane
	replicas   *pane
	slots      *pane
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
		clock:    clock,
		fetch:    dao.NewReplication(database).Get,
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
// Rendering
// ---------------------------------------------------------------------------

// privilegeHint ends a note about rows the server withheld from this role,
// here and in the maintenance view: what would make them visible.
const privilegeHint = "grant pg_monitor or pg_read_all_stats to this role"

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
		if rowMatches(f, render.ReplicaCells(r)...) {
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
	for _, sl := range render.SortSlots(st.Slots) {
		if rowMatches(f, render.SlotCells(sl)...) {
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
			p.item(render.ReplicaKey(r), render.ColorMuted, render.ReplicaName(r), strconv.Itoa(r.PID), "hidden", "hidden", "-", "-", "-", "-", "-", "-", "-", "-")
			continue
		}
		p.item(render.ReplicaKey(r), render.ReplicaLevel(r).Color(), render.ReplicaCells(r)...)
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
		p.item(render.SlotKey(sl), render.SlotLevel(sl).Color(), render.SlotCells(sl)...)
	}
	p.note("Sorted by retained WAL. An inactive slot keeps its WAL on disk until a consumer reads it.", render.ColorMuted)
	p.end(row, key)
}

// renderStandby fills the standby pane and reports whether it is shown (a
// filter can hide it).
func (v *Replication) renderStandby(sb client.StandbyStatus, filter string) bool {
	cells := render.StandbyCells(sb)
	if !rowMatches(filter, cells...) {
		return false
	}
	p := v.standby
	row, key := p.reset(&v.status, "STANDBY (this server is in recovery)",
		"WAL RECEIVER", "STATUS", "PRIMARY", "SLOT", "RECEIVED", "REPLAYED", "GAP", "REPLAY DELAY", "REPLAY", "LAST MSG")
	color := render.StandbyLevel(sb).Color()
	if sb.ReceiverHidden {
		color = render.ColorMuted
	}
	p.item(render.StandbyKey, color, cells...)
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
