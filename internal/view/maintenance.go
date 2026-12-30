package view

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/theme"
	"github.com/fraser-isbester/tusk/internal/watch"
)

// Maintenance is the maintenance view: what vacuum, analyze, create index and
// cluster are doing now, how close each database and table is to needing a
// freeze, what holds back the cleanup, and the tables with the most to clean.
// It only reads; there is no VACUUM or kill here.
type Maintenance struct {
	stack      *paneStack
	jobs       *pane
	databases  *pane
	holders    *pane
	tables     *pane
	db         client.Source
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
		db:        database,
		clock:     clock,
		fetch:     database.GetMaintenance,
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
		if tableKey(t) == key {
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
// Thresholds and formatting: pure, so they can be specified without a table.
// ---------------------------------------------------------------------------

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

// xidLevel rates an XID age by how far along it is toward the freeze limit and
// toward wraparound.
func xidLevel(freezePct, wrapPct float64) level {
	switch pct := max(freezePct, wrapPct); {
	case pct >= xidCritPercent:
		return levelCrit
	case pct >= xidWarnPercent:
		return levelWarn
	}
	return levelOK
}

// deadLevel rates a table's dead tuples: many, and a large share of the table.
func deadLevel(t client.TableMaintenance) level {
	if t.Dead < deadMinTuples {
		return levelOK
	}
	switch r := t.DeadRatio(); {
	case r >= deadCritRatio:
		return levelCrit
	case r >= deadWarnRatio:
		return levelWarn
	}
	return levelOK
}

// tableLevel is the worse of a table's XID and dead-tuple levels.
func tableLevel(t client.TableMaintenance) level {
	return max(xidLevel(t.FreezePercent(), t.WraparoundPercent()), deadLevel(t))
}

func databaseLevel(d client.DatabaseAge, freezeMaxAge int64) level {
	return xidLevel(d.FreezePercent(freezeMaxAge), d.WraparoundPercent())
}

// holderLevel rates an xmin holder by the XID age of its horizon and, where it
// has one, how long its transaction has been open.
func holderLevel(h client.XminHolder, freezeMaxAge int64, now time.Time) level {
	pct := 0.0
	if freezeMaxAge > 0 {
		pct = float64(h.Age) / float64(freezeMaxAge) * 100
	}
	lvl := xidLevel(pct, float64(h.Age)/float64(client.WraparoundXIDs)*100)
	if h.Since != nil {
		switch open := now.Sub(*h.Since); {
		case open >= holderCritAge:
			lvl = max(lvl, levelCrit)
		case open >= holderWarnAge:
			lvl = max(lvl, levelWarn)
		}
	}
	return lvl
}

// jobLevel flags a vacuum that runs to prevent wraparound: the table is close
// to the limit and the job cannot be canceled by a lock request.
func jobLevel(j client.MaintenanceJob) level {
	switch {
	case j.Hidden:
		return levelOK
	case j.Wraparound:
		return levelCrit
	}
	return levelOK
}

// formatCount abbreviates a count: 950, 1.2K, 3.4M, 5.6B.
func formatCount(n int64) string {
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

func formatPercent(p float64) string {
	if p >= 100 {
		return fmt.Sprintf("%.0f%%", p)
	}
	return fmt.Sprintf("%.1f%%", p)
}

// formatRatio renders a fraction as a percentage.
func formatRatio(r float64) string { return formatPercent(r * 100) }

// progressBar draws pct (0-100) as filled and empty blocks of the given width.
func progressBar(pct float64, width int) string {
	n := int(min(max(pct, 0), 100)/100*float64(width) + 0.5)
	return strings.Repeat("█", n) + strings.Repeat("░", width-n)
}

// jobLabel names what a job is: its command, and whether autovacuum started it.
func jobLabel(j client.MaintenanceJob) string {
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

// jobProgress is the progress bar and block counts of a job, "-" when the
// server reports none (a hidden job, or a phase that counts tuples).
func jobProgress(j client.MaintenanceJob) string {
	pct, ok := j.Percent()
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%s %5.1f%%  %s/%s blk", progressBar(pct, 10), pct, formatCount(*j.BlocksDone), formatCount(*j.BlocksTotal))
}

// lastTime words when a table was last vacuumed or analyzed, and whether by
// autovacuum, given the manual and automatic times.
func lastTime(manual, auto *time.Time, now time.Time) string {
	switch {
	case manual == nil && auto == nil:
		return "never"
	case auto != nil && (manual == nil || auto.After(*manual)):
		return agoSince(*auto, now) + " (auto)"
	}
	return agoSince(*manual, now)
}

func agoSince(t, now time.Time) string {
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

func jobKey(j client.MaintenanceJob) string     { return "job/" + strconv.Itoa(j.PID) }
func dbAgeKey(d client.DatabaseAge) string      { return "db/" + d.Name }
func holderKey(h client.XminHolder) string      { return "holder/" + string(h.Kind) + "/" + h.ID }
func tableKey(t client.TableMaintenance) string { return "table/" + t.Schema + "." + t.Name }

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
		if rowMatches(f, jobCells(j)...) {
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
			p.item(jobKey(j), render.ColorMuted, jobCells(j)...)
			continue
		}
		p.item(jobKey(j), jobLevel(j).color(), jobCells(j)...)
	}
	if hidden > 0 {
		p.note(fmt.Sprintf("%d job(s) hidden: this role cannot see their details. To see them, %s.", hidden, privilegeHint), render.ColorMuted)
	} else if !st.SeesAll {
		p.note(privilegeNote, render.ColorMuted)
	}
	p.end(row, key)
}

func jobCells(j client.MaintenanceJob) []string {
	if j.Hidden {
		return []string{jobLabel(j), strconv.Itoa(j.PID), j.Database, "hidden", "-", "-", durOrDash(j.Duration), render.OrDash(j.User)}
	}
	target := j.Database
	if j.Table != "" {
		target = j.Database + "." + j.Table
	}
	return []string{
		jobLabel(j), strconv.Itoa(j.PID), render.OrDash(target), render.OrDash(j.Phase), jobProgress(j),
		strconv.FormatInt(j.IndexPasses, 10), durOrDash(j.Duration), render.OrDash(j.User),
	}
}

func durOrDash(d *time.Duration) string {
	if d == nil {
		return "-"
	}
	return render.FormatDuration(*d)
}

func (v *Maintenance) renderDatabases(st *client.MaintenanceStatus) {
	p, f := v.databases, v.filterText
	var ages []client.DatabaseAge
	for _, d := range st.Databases {
		if rowMatches(f, databaseCells(d, st)...) {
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
		p.item(dbAgeKey(d), databaseLevel(d, st.FreezeMaxAge).color(), databaseCells(d, st)...)
	}
	p.end(row, key)
}

func databaseCells(d client.DatabaseAge, st *client.MaintenanceStatus) []string {
	name := d.Name
	if d.Name == st.Database {
		name += " (connected)"
	}
	return []string{name, formatCount(d.XIDAge), formatPercent(d.FreezePercent(st.FreezeMaxAge)), formatPercent(d.WraparoundPercent())}
}

func (v *Maintenance) renderHolders(st *client.MaintenanceStatus, now time.Time) {
	p, f := v.holders, v.filterText
	var holders []client.XminHolder
	for _, h := range st.Holders {
		if rowMatches(f, holderCells(h, now)...) {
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
		p.item(holderKey(h), holderLevel(h, st.FreezeMaxAge, now).color(), holderCells(h, now)...)
	}
	if len(holders) > 0 && f == "" {
		p.note("Dead rows newer than the top holder's xmin cannot be removed: end that transaction, drop the slot, or roll back the prepared transaction.", render.ColorMuted)
	}
	if !st.SeesAll {
		p.note(privilegeNote, render.ColorMuted)
	}
	p.end(row, key)
}

func holderCells(h client.XminHolder, now time.Time) []string {
	openFor := "-"
	if h.Since != nil {
		openFor = render.FormatDuration(now.Sub(*h.Since))
	}
	id := h.ID
	if h.Kind == client.HolderSession {
		id = "pid " + h.ID
	}
	return []string{string(h.Kind), id, formatCount(h.Age), openFor, render.OrDash(h.User), render.OrDash(h.Detail), render.OrDash(render.CollapseSpace(h.Query))}
}

func (v *Maintenance) renderTables(st *client.MaintenanceStatus, now time.Time) {
	p, f := v.tables, v.filterText
	var tables []client.TableMaintenance
	for _, t := range st.Tables {
		if rowMatches(f, tableCells(t, now)...) {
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
		p.item(tableKey(t), tableLevel(t).color(), tableCells(t, now)...)
	}
	if len(st.Tables) >= maxTableRows {
		p.note(fmt.Sprintf("Only the first %d tables are read.", maxTableRows), render.ColorMuted)
	}
	p.note("DEAD % is dead / (live + dead) from statistics, not a bloat estimate. % FREEZE is XID age against autovacuum_freeze_max_age", render.ColorMuted)
	p.note("(autovacuum is forced at 100%); % WRAP is against the 2^31 limit, where the database stops accepting writes. Enter opens the table.", render.ColorMuted)
	p.end(row, key)
}

func tableCells(t client.TableMaintenance, now time.Time) []string {
	return []string{
		t.Schema + "." + t.Name, formatCount(t.Dead), formatRatio(t.DeadRatio()), formatCount(t.Live),
		lastTime(t.LastVacuum, t.LastAutovacuum, now), lastTime(t.LastAnalyze, t.LastAutoanalyze, now),
		formatCount(t.XIDAge), formatPercent(t.FreezePercent()), formatPercent(t.WraparoundPercent()),
	}
}
