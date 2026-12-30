package view

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/dao"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Maintenance is the maintenance view: what vacuum, analyze, create index and
// cluster are doing now, how close each database and table is to needing a
// freeze, what holds back the cleanup, and the tables with the most to clean.
// It only reads; there is no VACUUM or kill here.
//
// Like Replication it is a stack of panes over one status object, with the
// same seams: dao.Maintenance reads the status, package render says what each
// row shows and how severe it is, and the view paints the panes.
type Maintenance struct {
	stack      *paneStack
	jobs       *pane
	databases  *pane
	holders    *pane
	tables     *pane
	fetch      func(context.Context) (*client.MaintenanceStatus, error)
	status     fetchStatus
	data       *client.MaintenanceStatus
	filterText string
	health     health.Reporter
	mu         sync.Mutex
	ticker     *watch.Ticker
	clock      watch.Clock
	done       chan struct{}
}

// maintenanceInterval is as slow as the other catalog views: each fetch scans
// pg_stat_user_tables and pg_class, and the picture changes over minutes.
const maintenanceInterval = 10 * time.Second

// NewMaintenanceView creates the maintenance view.
func NewMaintenanceView(database client.Source, clock watch.Clock) *Maintenance {
	v := &Maintenance{
		jobs:      newPane(),
		databases: newPane(),
		holders:   newPane(),
		tables:    newPane(),
		clock:     clock,
		fetch:     dao.NewMaintenance(database).Get,
		health:    health.Discard,
	}
	// The tables are what Enter opens, so the cursor starts there.
	v.stack = newPaneStack(v.jobs, v.databases, v.holders, v.tables)
	v.stack.home = v.tables
	return v
}

// Table returns the table of the pane that has the cursor.
func (v *Maintenance) Table() *tview.Table { return v.stack.current().t }

// Primitive is what the app puts on the page: all the panes.
func (v *Maintenance) Primitive() tview.Primitive { return v.stack.root }

// SetHealth directs fetch outcomes to r. Call before Start.
func (v *Maintenance) SetHealth(r health.Reporter) {
	if r != nil {
		v.health = r
	}
}

// SetFetch replaces the data source, for specs that run the view without a
// database. Call it before Start.
func (v *Maintenance) SetFetch(f func(context.Context) (*client.MaintenanceStatus, error)) {
	v.fetch = f
}

// Load replaces the data as a successful fetch would and redraws. Call it on
// the UI goroutine.
func (v *Maintenance) Load(st *client.MaintenanceStatus) {
	v.mu.Lock()
	v.data = st
	v.status.succeeded(time.Now())
	v.mu.Unlock()
	v.render()
}

// ItemCount is the number of running jobs and listed tables.
func (v *Maintenance) ItemCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.data == nil {
		return 0
	}
	return len(v.data.Jobs) + len(v.data.Tables)
}

// SetFilter sets the filter text; it matches any column of any row.
func (v *Maintenance) SetFilter(text string) {
	v.mu.Lock()
	v.filterText = text
	v.mu.Unlock()
	v.render()
}

// SelectedTable is the table under the cursor, when the cursor is in the
// tables pane.
func (v *Maintenance) SelectedTable() (client.TableMaintenance, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.stack.current() != v.tables || v.data == nil {
		return client.TableMaintenance{}, false
	}
	key := v.tables.selectedKey()
	for _, t := range v.data.Tables {
		if render.TableKey(t) == key {
			return t, true
		}
	}
	return client.TableMaintenance{}, false
}

// OnSelectTable calls f with the schema and name of a table when Enter is
// pressed on its row. Call before Start.
func (v *Maintenance) OnSelectTable(f func(schema, name string)) {
	v.tables.t.SetSelectedFunc(func(_, _ int) {
		if t, ok := v.SelectedTable(); ok {
			f(t.Schema, t.Name)
		}
	})
}

// Start begins the background refresh loop.
func (v *Maintenance) Start(app UI) {
	v.Stop() // a second Start must not orphan the first loop
	done := make(chan struct{})
	ticker := v.clock.NewTicker(maintenanceInterval)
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
func (v *Maintenance) Stop() {
	if v.ticker != nil {
		v.ticker.Stop()
	}
	if v.done != nil {
		close(v.done)
		v.done = nil
	}
}

func (v *Maintenance) refresh() {
	data, err := fetchWithTimeout(v.fetch)
	v.health.Report("maintenance", err)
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
func (v *Maintenance) selectedKey() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stack.current().selectedKey()
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

// Panes show at most this many rows each; the rest are counted in a note.
const (
	// maxTableRows is how many tables the server is asked for.
	maxTableRows    = 100
	maxJobRows      = 6
	maxDatabaseRows = 5
	maxHolderRows   = 5
)

const privilegeNote = "Other roles' sessions are not visible to this role, so jobs and holders may be missing: grant pg_monitor or pg_read_all_stats."

func (v *Maintenance) render() {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.data == nil || (v.status.err != nil && !v.status.loaded()) {
		// Nothing has loaded: say why (or nothing, before the first fetch).
		row, key := v.tables.reset(&v.status, "MAINTENANCE")
		if v.status.err != nil {
			v.tables.message("Cannot load: "+v.status.problem().Message, theme.ColorRed)
		}
		v.tables.end(row, key)
		v.stack.show(v.tables)
		return
	}

	st, now := v.data, time.Now()
	v.renderJobs(st)
	v.renderDatabases(st)
	v.renderHolders(st, now)
	v.renderTables(st, now)
	v.stack.show(v.jobs, v.databases, v.holders, v.tables)
}

func (v *Maintenance) renderJobs(st *client.MaintenanceStatus) {
	p, f := v.jobs, v.filterText
	var jobs []client.MaintenanceJob
	for _, j := range st.Jobs {
		if rowMatches(f, render.JobCells(j)...) {
			jobs = append(jobs, j)
		}
	}
	row, key := p.reset(&v.status, fmt.Sprintf("RUNNING MAINTENANCE (%d)", len(jobs)),
		"JOB", "PID", "DATABASE / TABLE", "PHASE", "PROGRESS", "INDEX PASSES", "RUNNING", "USER")
	switch {
	case len(jobs) == 0 && f != "":
		p.message("No running job matches the filter.", render.ColorMuted)
	case len(jobs) == 0:
		p.message("No vacuum, analyze, create index or cluster is running.", render.ColorMuted)
	}
	hidden := 0
	for i, j := range jobs {
		if i == maxJobRows {
			p.note(fmt.Sprintf("%d more running", len(jobs)-maxJobRows), render.ColorMuted)
			break
		}
		if j.Hidden {
			hidden++
			p.item(render.JobKey(j), render.ColorMuted, render.JobCells(j)...)
			continue
		}
		p.item(render.JobKey(j), render.JobLevel(j).Color(), render.JobCells(j)...)
	}
	if hidden > 0 {
		p.note(fmt.Sprintf("%d job(s) hidden: this role cannot see their details. To see them, %s.", hidden, privilegeHint), render.ColorMuted)
	} else if !st.SeesAll {
		p.note(privilegeNote, render.ColorMuted)
	}
	p.end(row, key)
}

func (v *Maintenance) renderDatabases(st *client.MaintenanceStatus) {
	p, f := v.databases, v.filterText
	var ages []client.DatabaseAge
	for _, d := range st.Databases {
		if rowMatches(f, render.DatabaseCells(d, st)...) {
			ages = append(ages, d)
		}
	}
	row, key := p.reset(&v.status, "DATABASE XID AGE  age(datfrozenxid)", "DATABASE", "XID AGE", "% OF FREEZE MAX", "% TO WRAPAROUND")
	if len(ages) == 0 {
		p.message("No database matches the filter.", render.ColorMuted)
	}
	for i, d := range ages {
		if i == maxDatabaseRows {
			p.note(fmt.Sprintf("%d more databases, younger", len(ages)-maxDatabaseRows), render.ColorMuted)
			break
		}
		p.item(render.DBAgeKey(d), render.DatabaseLevel(d, st.FreezeMaxAge).Color(), render.DatabaseCells(d, st)...)
	}
	p.end(row, key)
}

func (v *Maintenance) renderHolders(st *client.MaintenanceStatus, now time.Time) {
	p, f := v.holders, v.filterText
	var holders []client.XminHolder
	for _, h := range st.Holders {
		if rowMatches(f, render.HolderCells(h, now)...) {
			holders = append(holders, h)
		}
	}
	row, key := p.reset(&v.status, "OLDEST XMIN HOLDERS  what keeps vacuum from removing dead rows",
		"HOLDER", "ID", "AGE (XIDs)", "OPEN FOR", "USER", "DETAIL", "QUERY")
	switch {
	case len(holders) == 0 && f != "":
		p.message("No holder matches the filter.", render.ColorMuted)
	case len(holders) == 0:
		p.message("Nothing holds back vacuum: no open transaction, prepared transaction, slot or standby feedback has an xmin.", render.ColorMuted)
	}
	for i, h := range holders {
		if i == maxHolderRows {
			p.note(fmt.Sprintf("%d more holders, younger", len(holders)-maxHolderRows), render.ColorMuted)
			break
		}
		p.item(render.HolderKey(h), render.HolderLevel(h, st.FreezeMaxAge, now).Color(), render.HolderCells(h, now)...)
	}
	if len(holders) > 0 && f == "" {
		p.note("Dead rows newer than the top holder's xmin cannot be removed: end that transaction, drop the slot, or roll back the prepared transaction.", render.ColorMuted)
	}
	if !st.SeesAll {
		p.note(privilegeNote, render.ColorMuted)
	}
	p.end(row, key)
}

func (v *Maintenance) renderTables(st *client.MaintenanceStatus, now time.Time) {
	p, f := v.tables, v.filterText
	var tables []client.TableMaintenance
	for _, t := range st.Tables {
		if rowMatches(f, render.TableCells(t, now)...) {
			tables = append(tables, t)
		}
	}
	row, key := p.reset(&v.status, fmt.Sprintf("TABLES IN %s (%d)  by XID age, then dead tuples", st.Database, len(tables)),
		"TABLE", "DEAD", "DEAD %", "LIVE", "LAST VACUUM", "LAST ANALYZE", "XID AGE", "% FREEZE", "% WRAP")
	switch {
	case len(tables) == 0 && f != "":
		p.message("No table matches the filter.", render.ColorMuted)
	case len(tables) == 0:
		p.message("No tables in "+st.Database+".", render.ColorMuted)
	}
	for _, t := range tables {
		p.item(render.TableKey(t), render.TableLevel(t).Color(), render.TableCells(t, now)...)
	}
	if len(st.Tables) >= maxTableRows {
		p.note(fmt.Sprintf("Only the first %d tables are read.", maxTableRows), render.ColorMuted)
	}
	p.note("DEAD % is dead / (live + dead) from statistics, not a bloat estimate. % FREEZE is XID age against autovacuum_freeze_max_age", render.ColorMuted)
	p.note("(autovacuum is forced at 100%); % WRAP is against the 2^31 limit, where the database stops accepting writes. Enter opens the table.", render.ColorMuted)
	p.end(row, key)
}
