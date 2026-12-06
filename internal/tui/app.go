package tui

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/blocking"
	"github.com/fraser-isbester/tusk/internal/clipboard"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/snapshot"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
	"github.com/fraser-isbester/tusk/internal/tui/views"
)

// helpPage is the page name of the help screen.
const helpPage = "help-detail"

// View is the interface all resource views implement.
type View interface {
	Table() *tview.Table
	Start(app *tview.Application)
	Stop()
	ItemCount() int
	SetFilter(text string)
}

// App is the root TUI application.
type App struct {
	app      *tview.Application
	db       *db.DB
	profile  string
	color    string
	readonly bool

	// profileColor is the parsed profile color, ColorDefault when unset or
	// invalid. colorWarning holds the one-time notice for an invalid value.
	profileColor tcell.Color
	colorWarning string
	config       *config.Config

	layout    *tview.Flex
	header    *tview.TextView
	tabBar    *tview.TextView
	status    *tview.TextView
	pages     *tview.Pages
	viewOrder []string

	cmdPrompt   *tview.InputField
	cmdBox      *tview.Flex
	filterInput *tview.InputField
	filterBox   *tview.Flex

	viewMap      map[string]View
	activeView   string
	queryHistory *db.QueryHistory
	poller       *snapshot.Poller
	refresher    *refresh.Refresher
	display      *refresh.Display
	health       *health.Tracker
	viewStack    []string
	registry     *CommandRegistry

	// detailStops tracks every page opened through showDetail. The value stops
	// the page's background refresh (nil for pages that have none).
	detailStops map[string]func()

	mu            sync.Mutex
	serverVersion string
	serverUptime  time.Duration
	connCount     int
	connMax       int
	activeConns   int
	idleConns     int
	idleTxnConns  int
	cacheHitRatio float64
	tps           int64
	prevXactTotal int64
	prevTime      time.Time

	engine *rules.Engine

	// snapshots holds the latest poller snapshot for the rule editor's live preview.
	snapshots *views.SnapshotCache
	// Cancel and terminate. killer is nil without a database.
	safety       rules.Safety
	confirmKills bool
	guards       *rules.Guards
	killer       *views.Killer
	modalOpen    bool            // a kill confirmation is on screen
	modalFocus   tview.Primitive // what had focus before it opened

	// Clipboard (see copy.go). clip is chosen at startup; tty writes OSC 52
	// sequences and post runs a function on the event loop, both replaceable
	// by specs. flash is the status-bar message shown in place of the hints.
	explainer       views.Explainer // plans statements for the e key (see explain.go)
	explainDisabled bool            // explain: off

	clip     clipboard.Clipboard
	clipSel  clipboard.Selection
	clipMode clipboard.Mode
	tty      func(seq string) error
	post     func(func())
	now      func() time.Time
	flashMu  sync.Mutex
	flash    flash

	connUser string

	promptActive bool
	promptMode   string
	filterActive bool
	filterText   string
}

// Option customizes an App.
type Option func(*options)

type options struct {
	refreshInterval time.Duration
	safety          rules.Safety
	confirmKills    bool
	clipMode        clipboard.Mode
	clip            clipboard.Clipboard
	explainer       views.Explainer
	explainOff      bool
}

// WithClipboardMode picks the clipboard mechanism (the `clipboard:` setting).
// The default is clipboard.Auto.
func WithClipboardMode(m clipboard.Mode) Option {
	return func(o *options) { o.clipMode = m }
}

// WithClipboard replaces the clipboard outright, for specs.
func WithClipboard(c clipboard.Clipboard) Option {
	return func(o *options) { o.clip = c }
}

// WithSafety sets the protect: limits that cancel and terminate must pass. It
// should be the profile's, the same the engine runs with. The default is
// rules.DefaultSafety.
func WithSafety(s rules.Safety) Option { return func(o *options) { o.safety = s } }

// WithConfirmKills sets whether cancel and terminate ask first. The default is
// true; false is the profile's confirm_kills: false.
func WithConfirmKills(confirm bool) Option { return func(o *options) { o.confirmKills = confirm } }

// WithRefreshInterval sets how often the snapshot poller, the fast views and
// the header refresh. Slow views keep their own, longer cadence. Non-positive
// values are ignored, leaving the 2s default.
func WithRefreshInterval(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.refreshInterval = d
		}
	}
}

func NewApp(database *db.DB, cfg *config.Config, profileName, profileColor, connUser string, readonly bool, engine *rules.Engine, opts ...Option) *App {
	o := options{refreshInterval: config.DefaultRefreshInterval, safety: rules.DefaultSafety(), confirmKills: true}
	for _, opt := range opts {
		opt(&o)
	}
	refresher := refresh.New(o.refreshInterval)
	// Slow views fetch every 30s at the least; a report must outlive that.
	tracker := health.NewTracker(health.WithTTL(max(health.DefaultTTL, 4*o.refreshInterval)))
	poller := snapshot.NewPoller(database, o.refreshInterval, snapshot.WithHealth(tracker))
	a := &App{
		app:          tview.NewApplication(),
		db:           database,
		profile:      profileName,
		color:        profileColor,
		readonly:     readonly || (database != nil && database.ReadOnly()),
		config:       cfg,
		connUser:     connUser,
		engine:       engine,
		snapshots:    views.NewSnapshotCache(),
		viewMap:      make(map[string]View),
		detailStops:  make(map[string]func()),
		registry:     NewCommandRegistry(),
		queryHistory: db.NewQueryHistory(50),
		poller:       poller,
		refresher:    refresher,
		display:      refresh.NewDisplay(poller, refresher),
		safety:       o.safety,
		confirmKills: o.confirmKills,
		health:       tracker,
		tty:          clipboard.DevTTY(),
		now:          time.Now,
	}
	a.post = func(f func()) { a.app.QueueUpdateDraw(f) }
	a.explainDisabled = o.explainOff
	switch {
	case o.explainer != nil:
		a.explainer = o.explainer
	case database != nil:
		a.explainer = database
	}
	a.clipMode = o.clipMode
	if a.clipMode == "" {
		a.clipMode = clipboard.Auto
	}
	if o.clip != nil {
		a.clip = o.clip
	} else {
		a.clipSel = clipboard.Select(a.clipMode, clipboard.OSEnv(), a.writeTerminal)
		a.clip = a.clipSel.Clipboard
	}

	if c, err := theme.ParseColor(profileColor); err != nil {
		a.colorWarning = fmt.Sprintf("Profile %q: %s.\nThe default colors are used instead.", profileName, err)
	} else {
		a.profileColor = c
	}
	a.setupKiller()

	a.buildLayout()
	a.registerViews()
	a.activeView = "queries"
	a.switchView("queries")
	a.setupKeys()
	a.wireNavigation()

	return a
}

// setupKiller builds the guards and the Killer every view shares. With an
// engine the guards are its own, so manual actions and kills from the views
// are refused by the same code with the same cached role list.
func (a *App) setupKiller() {
	if a.db == nil {
		return
	}
	a.guards = rules.NewGuards(a.safety, a.db)
	if a.engine != nil {
		a.guards = a.engine.Guards()
	}
	a.killer = views.NewKiller(a.db, a.guards, a, a.confirmKills)
	a.killer.SetAfterSignal(a.poller.Refresh)
}

// ShowModal puts p over the current view and focuses it (views.KillHost).
func (a *App) ShowModal(p tview.Primitive) {
	a.modalFocus = a.app.GetFocus()
	a.modalOpen = true
	a.pages.AddPage("kill-confirm", p, true, true)
	a.app.SetFocus(p)
}

// CloseModal removes the dialog and gives focus back (views.KillHost).
func (a *App) CloseModal() {
	a.modalOpen = false
	a.pages.RemovePage("kill-confirm")
	if a.modalFocus != nil {
		a.app.SetFocus(a.modalFocus)
		a.modalFocus = nil
	}
}

// notify shows a view's one-line message (a refusal, a read-only notice) in
// the status bar. Call it on the event loop.
func (a *App) notify(msg string) { a.flashStatus(msg, flashWarn) }

// Flash shows msg in the status area (views.KillHost).
func (a *App) Flash(msg string) { a.flashStatus(msg, flashWarn) }

// Post runs f on the UI goroutine (views.KillHost). Call it from another
// goroutine only: it queues, and queueing from the UI goroutine can deadlock.
func (a *App) Post(f func()) { a.app.QueueUpdateDraw(f) }

func (a *App) buildLayout() {
	a.header = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	a.header.SetBackgroundColor(tcell.ColorDefault)

	a.viewOrder = []string{"queries", "transactions", "sessions", "tables", "locks", "blocking", "indexes", "slow", "databases", "roles", "replication", "maintenance", "rules", "violations"}

	a.tabBar = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	a.tabBar.SetBackgroundColor(theme.ColorHeaderBg)

	a.status = tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	a.status.SetBackgroundColor(theme.ColorHeaderBg)

	a.cmdPrompt = tview.NewInputField().
		SetLabel(": ").
		SetFieldBackgroundColor(tcell.ColorDefault).
		SetLabelColor(theme.ColorLogo)
	a.cmdPrompt.SetBackgroundColor(tcell.ColorDefault)

	a.cmdBox = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.cmdPrompt, 1, 0, true)
	a.cmdBox.SetBorder(true).
		SetBorderColor(theme.ColorBorder).
		SetBackgroundColor(tcell.ColorDefault)

	a.filterInput = tview.NewInputField().
		SetLabel("/ ").
		SetLabelColor(theme.ColorLogo).
		SetFieldBackgroundColor(tcell.ColorDefault).
		SetFieldTextColor(tcell.ColorWhite)
	a.filterInput.SetBackgroundColor(tcell.ColorDefault)

	a.filterBox = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.filterInput, 1, 0, true)
	a.filterBox.SetBorder(true).
		SetBorderColor(theme.ColorBorder).
		SetBackgroundColor(tcell.ColorDefault)

	a.pages = tview.NewPages()
	a.pages.SetBackgroundColor(tcell.ColorDefault)

	a.layout = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.header, 8, 0, false).
		AddItem(a.tabBar, 1, 0, false).
		AddItem(a.pages, 0, 1, true).
		AddItem(a.status, 1, 0, false)
	a.layout.SetBackgroundColor(tcell.ColorDefault)
}

func (a *App) registerViews() {
	qv := views.NewQueriesView(a.db, a.display)
	qv.SetNotify(a.notify)
	qv.SetKiller(a.killer)
	if a.engine != nil {
		qv.SetEngine(a.engine)
	}
	a.viewMap["queries"] = qv

	tv := views.NewTransactionsView(a.db, a.display)
	tv.SetNotify(a.notify)
	tv.SetKiller(a.killer)
	tv.SetQueryHistory(a.queryHistory)
	if a.engine != nil {
		tv.SetEngine(a.engine)
	}
	a.viewMap["transactions"] = tv

	cv := views.NewConnectionsView(a.db, a.refresher)
	cv.SetHealth(a.health)
	a.viewMap["sessions"] = cv
	tbv := views.NewTablesView(a.db, a.refresher)
	tbv.SetHealth(a.health)
	a.viewMap["tables"] = tbv
	lv := views.NewLocksView(a.db, a.display)
	lv.SetNotify(a.notify)
	lv.SetKiller(a.killer)
	a.viewMap["locks"] = lv
	a.viewMap["blocking"] = views.NewBlockingView(a.display)
	iv := views.NewIndexesView(a.db, a.refresher)
	iv.SetHealth(a.health)
	a.viewMap["indexes"] = iv
	sqv := views.NewSlowQueriesView(a.db, a.refresher)
	sqv.SetHealth(a.health)
	a.viewMap["slow"] = sqv
	dv := views.NewDatabasesView(a.db, a.refresher)
	dv.SetHealth(a.health)
	a.viewMap["databases"] = dv
	rv := views.NewRolesView(a.db, a.refresher)
	rv.SetHealth(a.health)
	a.viewMap["roles"] = rv
	rpv := views.NewReplicationView(a.db, a.refresher)
	rpv.SetHealth(a.health)
	a.viewMap["replication"] = rpv
	mtv := views.NewMaintenanceView(a.db, a.refresher)
	mtv.SetHealth(a.health)
	a.viewMap["maintenance"] = mtv
	a.viewMap["rules"] = views.NewRulesView(a.engine, a.refresher)
	a.viewMap["violations"] = views.NewViolationsView(a.engine, a.refresher)

	for name, v := range a.viewMap {
		a.pages.AddPage(name, pagePrimitive(v), true, false)
	}
}

// pagePrimitive is what a view puts on its page: its table, or, for a view
// made of several panes, all of them. Table still names the pane with focus.
func pagePrimitive(v View) tview.Primitive {
	if p, ok := v.(interface{ Primitive() tview.Primitive }); ok {
		return p.Primitive()
	}
	return v.Table()
}

func (a *App) switchView(name string) {
	if _, ok := a.viewMap[name]; !ok {
		return
	}
	// Clear any active filter when switching views
	if a.filterText != "" {
		a.hideFilter()
	}
	_, onList := a.viewMap[a.activeView]
	leavingDetail := !onList
	if leavingDetail {
		// Jumping from a detail page to another top-level view: tear down every
		// open detail page and the list view underneath, which is still
		// subscribed. Stop is idempotent, so stopping them all is safe.
		a.closeDetails()
		for _, v := range a.viewMap {
			v.Stop()
		}
	} else {
		a.viewMap[a.activeView].Stop()
	}
	if a.activeView != name && !leavingDetail {
		a.viewStack = append(a.viewStack, a.activeView)
	}
	a.activeView = name
	a.pages.SwitchToPage(name)
	v := a.viewMap[name]
	v.Start(a.app)
	a.app.SetFocus(v.Table())
	a.updateTabBar()
	a.updateStatus()
}

func (a *App) setupKeys() {
	a.app.SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
		// A kill confirmation owns the keyboard: y, n, Esc, Tab and Enter mean
		// something else everywhere below. Only Ctrl-C still quits.
		if a.modalOpen {
			if evt.Key() == tcell.KeyCtrlC {
				a.app.Stop()
				return nil
			}
			return evt
		}
		// When filter input has focus, handle Esc/Enter
		if a.filterActive {
			switch evt.Key() {
			case tcell.KeyEscape:
				a.hideFilter()
				return nil
			case tcell.KeyEnter:
				// Keep filter box visible, just move focus back to table
				a.filterActive = false
				if v, ok := a.viewMap[a.activeView]; ok {
					a.app.SetFocus(v.Table())
				}
				return nil
			}
			return evt
		}

		if a.promptActive {
			return evt
		}
		// Typing into a form field must not trigger global keys, but Esc still
		// closes the page the field is on.
		if a.textInputFocused() && evt.Key() != tcell.KeyEscape {
			return evt
		}

		switch evt.Key() {
		case tcell.KeyEscape:
			if len(a.viewStack) > 0 {
				oldView := a.activeView
				prev := a.viewStack[len(a.viewStack)-1]
				a.viewStack = a.viewStack[:len(a.viewStack)-1]
				if strings.HasSuffix(oldView, "-detail") || strings.HasPrefix(oldView, "queries-") {
					a.removeDetail(oldView)
				}
				// Set activeView to prev so switchView doesn't re-push
				a.activeView = prev
				a.switchView(prev)
				return nil
			}
		case tcell.KeyRune:
			switch evt.Rune() {
			case ':':
				a.showPrompt("command")
				return nil
			case '/':
				a.showFilter()
				return nil
			case '?', 'h':
				a.toggleHelp()
				return nil
			case 'p':
				a.togglePause()
				return nil
			case 'r':
				a.refresher.Refresh()
				return nil
			case 'y':
				a.copySelected(false)
				return nil
			case 'Y':
				a.copySelected(true)
				return nil
			case 'e':
				// Only where there is a statement to explain; elsewhere the
				// key belongs to the view (Rules: edit).
				if a.explainSelected() {
					return nil
				}
			case 'q':
				a.app.Stop()
				return nil
			}
		case tcell.KeyLeft:
			a.cycleTab(-1)
			return nil
		case tcell.KeyRight:
			a.cycleTab(1)
			return nil
		case tcell.KeyCtrlC:
			a.app.Stop()
			return nil
		}
		return evt
	})
}

// textInputFocused reports whether the focused widget takes typed text, so
// global single-letter keys must type instead of acting.
func (a *App) textInputFocused() bool {
	switch a.app.GetFocus().(type) {
	case *tview.InputField, *tview.TextArea, *tview.DropDown:
		return true
	}
	return false
}

// togglePause pauses or resumes every periodic refresh on screen. Rules
// evaluation is deliberately unaffected; see refresh.Display.
func (a *App) togglePause() {
	a.refresher.Toggle()
	a.updateStatus()
	a.updateHeader()
}

// pauseBadge is the PAUSED indicator with data age, or "" when running.
func (a *App) pauseBadge() string {
	age, paused := a.refresher.Staleness()
	if !paused {
		return ""
	}
	return fmt.Sprintf("[#000000:#FF5F5F:b] PAUSED %s [-:-:-]", formatAge(age))
}

// formatAge renders a staleness duration compactly: 12s, 3m05s, 1h02m.
func formatAge(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func (a *App) showPrompt(mode string) {
	a.promptActive = true
	a.promptMode = mode
	a.cmdPrompt.SetText("")

	a.layout.RemoveItem(a.pages)
	a.layout.RemoveItem(a.status)
	a.layout.AddItem(a.cmdBox, 3, 0, true)
	a.layout.AddItem(a.pages, 0, 1, false)
	a.layout.AddItem(a.status, 1, 0, false)
	a.app.SetFocus(a.cmdPrompt)

	a.cmdPrompt.SetDoneFunc(func(key tcell.Key) {
		text := a.cmdPrompt.GetText()
		a.hidePrompt()
		if key == tcell.KeyEnter && text != "" {
			if viewName, ok := a.registry.Match(text); ok {
				a.switchView(viewName)
			}
		}
	})
}

func (a *App) hidePrompt() {
	a.promptActive = false
	a.layout.RemoveItem(a.cmdBox)
	if v, ok := a.viewMap[a.activeView]; ok {
		a.app.SetFocus(v.Table())
	}
}

func (a *App) showFilter() {
	a.filterActive = true
	a.filterInput.SetText("")
	a.filterText = ""

	a.filterInput.SetChangedFunc(func(text string) {
		a.filterText = text
		if v, ok := a.viewMap[a.activeView]; ok {
			v.SetFilter(text)
		}
		a.updateTabBar()
	})

	// Insert filterBox between crumbs and pages
	a.layout.RemoveItem(a.pages)
	a.layout.RemoveItem(a.status)
	a.layout.AddItem(a.filterBox, 3, 0, true)
	a.layout.AddItem(a.pages, 0, 1, false)
	a.layout.AddItem(a.status, 1, 0, false)
	a.app.SetFocus(a.filterInput)
}

func (a *App) hideFilter() {
	a.filterActive = false
	a.filterText = ""
	a.filterInput.SetText("")
	a.layout.RemoveItem(a.filterBox)

	if v, ok := a.viewMap[a.activeView]; ok {
		v.SetFilter("")
		a.app.SetFocus(v.Table())
	}
	a.updateTabBar()
}

// applyFilter shows the filter box pre-populated with text and applies it to the active view.
func (a *App) applyFilter(text string) {
	a.filterText = text
	a.filterInput.SetText(text)

	a.filterInput.SetChangedFunc(func(t string) {
		a.filterText = t
		if v, ok := a.viewMap[a.activeView]; ok {
			v.SetFilter(t)
		}
		a.updateTabBar()
	})

	if v, ok := a.viewMap[a.activeView]; ok {
		v.SetFilter(text)
	}

	// Show filter box if not already visible
	a.layout.RemoveItem(a.filterBox)
	a.layout.RemoveItem(a.pages)
	a.layout.RemoveItem(a.status)
	a.layout.AddItem(a.filterBox, 3, 0, false)
	a.layout.AddItem(a.pages, 0, 1, true)
	a.layout.AddItem(a.status, 1, 0, false)

	// Don't focus the filter input — keep focus on the table
	a.filterActive = false
	a.updateTabBar()
}

// blockedSessions is the number of sessions waiting on a lock in the latest
// displayed snapshot; 0 when there is none or its locks fetch failed.
func (a *App) blockedSessions() int {
	snap, ok := a.display.Latest()
	if !ok || snap.LocksErr != nil {
		return 0
	}
	return blocking.WaitingSessions(snap.Locks)
}

func (a *App) updateHeader() {
	a.mu.Lock()
	defer a.mu.Unlock()

	l := "[#D78700]"
	v := "[white]"
	c := "[#00D7FF]"
	g := "[#00D700]"
	y := "[#FFD700]"
	r := "[#FF5F5F]"

	logo := []string{
		"",
		"",
		"",
		c + ` _______ _     _ _______ _     _` + "[-]",
		c + `    |    |     | |______ |____/ ` + "[-]",
		c + `    |    |_____| ______| |    \_` + "[-]",
		"",
		"",
		"",
	}

	uptimeStr := "--"
	if a.serverUptime > 0 {
		uptimeStr = views.FormatDuration(a.serverUptime)
	}

	connParts := fmt.Sprintf("%s%d active[-]", g, a.activeConns)
	if n := a.blockedSessions(); n > 0 {
		connParts += fmt.Sprintf(" / %s%d blocked[-]", r, n)
	}
	if a.idleConns > 0 {
		connParts += fmt.Sprintf(" / %s%d idle[-]", y, a.idleConns)
	}
	if a.idleTxnConns > 0 {
		connParts += fmt.Sprintf(" / %s%d idle-in-txn[-]", r, a.idleTxnConns)
	}
	other := a.connCount - a.activeConns - a.idleConns - a.idleTxnConns
	if other > 0 {
		connParts += fmt.Sprintf(" / %d other", other)
	}

	cacheStr := "--"
	if a.cacheHitRatio > 0 {
		ratio := a.cacheHitRatio * 100
		cc := g
		if ratio < 95 {
			cc = r
		} else if ratio < 99 {
			cc = y
		}
		cacheStr = fmt.Sprintf("%s%.2f%%[-]", cc, ratio)
	}
	tpsStr := "--"
	if a.tps > 0 {
		tpsStr = fmt.Sprintf("%d/s", a.tps)
	}

	infoLines := []string{
		a.headerBadges(),
		fmt.Sprintf(" %sTusk[-]      %s%s[-]", c, v, a.serverVersion),
		fmt.Sprintf(" %sProfile:[-] %s%s", l, a.profileLabel(), readonlyBadge(a.readonly)),
		fmt.Sprintf(" %sUser:[-]    %s%s[-]", l, v, a.connUser),
		fmt.Sprintf(" %sUptime:[-]  %s%s[-]", l, v, uptimeStr),
		fmt.Sprintf(" %sConns:[-]   %s (max: %d)", l, connParts, a.connMax),
		fmt.Sprintf(" %sCache:[-]   %s   %sTPS:[-] %s%s[-]", l, cacheStr, l, v, tpsStr),
		fmt.Sprintf(" %sRefresh:[-] %s%s[-]", l, v, a.refresher.Interval()),
		"",
	}

	// Get terminal width for right-justification
	_, _, headerWidth, _ := a.header.GetInnerRect()
	if headerWidth <= 0 {
		headerWidth = 120
	}
	logoWidth := 34 // visual width of cyberlarge logo

	var lines []string
	for i := 0; i < len(infoLines) || i < len(logo); i++ {
		left := ""
		if i < len(infoLines) {
			left = infoLines[i]
		}
		if i < len(logo) {
			leftVisual := tview.TaggedStringWidth(left)
			pad := headerWidth - leftVisual - logoWidth
			if pad < 2 {
				pad = 2
			}
			lines = append(lines, left+strings.Repeat(" ", pad)+logo[i])
		} else {
			lines = append(lines, left)
		}
	}

	a.header.SetText(strings.Join(lines, "\n"))
}

// readonlyBadge marks a read-only profile in the header.
func readonlyBadge(readonly bool) string {
	if !readonly {
		return ""
	}
	return " [#000000:#FFD700:b] READONLY [-:-:-]"
}

// profileLabel is the profile name, shown as a chip in the profile's color
// when it has one so a production profile stands out.
func (a *App) profileLabel() string {
	if a.profileColor == tcell.ColorDefault {
		return fmt.Sprintf("[white]%s[-]", a.profile)
	}
	return fmt.Sprintf("[%s:%s:b] %s [-:-:-]", theme.ContrastFg(a.profileColor), theme.Hex(a.profileColor), a.profile)
}

// takeColorWarning returns the invalid-color notice once, then "".
func (a *App) takeColorWarning() string {
	w := a.colorWarning
	a.colorWarning = ""
	return w
}

// headerBadges is the top header row. Status badges (PAUSED, connection
// trouble) live here and in the status bar so they cannot be missed. Unlike
// the status bar it also spells out what is wrong and what to do about it.
func (a *App) headerBadges() string {
	var out string
	if b := a.pauseBadge(); b != "" {
		out += " " + b
	}
	st := a.health.Status()
	if st.State != health.Healthy {
		out += " " + a.healthBadge(st, time.Now())
		if p, ok := st.Problem(); ok {
			out += " [#FF5F5F]" + tview.Escape(p.Message) + "[-]"
		}
	}
	return out
}

// healthBadge is the connection indicator: a quiet dot while healthy, a loud
// badge naming the failing sources and the age of the last good data
// otherwise. Source names are fixed strings; problem text never goes here.
func (a *App) healthBadge(st health.Status, now time.Time) string {
	if st.State == health.Healthy {
		return "[#00D700]●[-] [#808080]ok[-]"
	}
	last := "no data yet"
	if age, ok := st.Age(now); ok {
		last = "last good " + formatAge(age) + " ago"
	}
	if st.State == health.Disconnected {
		return fmt.Sprintf("[#FFFFFF:#D70000:b] DISCONNECTED [-:-:-] [#FF5F5F]%s[-]", last)
	}
	names := make([]string, 0, len(st.Failures))
	for _, f := range st.Failures {
		names = append(names, f.Source)
	}
	if len(names) > 3 {
		names = append(names[:3], fmt.Sprintf("+%d", len(names)-3))
	}
	return fmt.Sprintf("[#000000:#FFD700:b] DEGRADED [-:-:-] [#FFD700]%s[-] [#808080]%s[-]", strings.Join(names, ", "), last)
}

func (a *App) cycleTab(dir int) {
	// Find current index in viewOrder
	current := -1
	for i, name := range a.viewOrder {
		if name == a.activeView || strings.HasPrefix(a.activeView, name+"-") {
			current = i
			break
		}
	}
	if current < 0 {
		return
	}
	next := (current + dir + len(a.viewOrder)) % len(a.viewOrder)
	// Skip views that don't exist in the viewMap
	for i := 0; i < len(a.viewOrder); i++ {
		name := a.viewOrder[next]
		if _, ok := a.viewMap[name]; ok {
			a.switchView(name)
			return
		}
		next = (next + dir + len(a.viewOrder)) % len(a.viewOrder)
	}
}

// parentView returns the logical parent view name for the active view.
// Detail pages like "query-detail" map back to "queries", "txn-detail" to "transactions", etc.
func (a *App) parentView() string {
	av := a.activeView
	if (av == explainPage || av == explainConfirmPage) && len(a.viewStack) > 0 {
		// The explain page belongs to whatever opened it.
		av = a.viewStack[len(a.viewStack)-1]
	}
	if strings.HasPrefix(av, "query-detail") || strings.HasPrefix(av, "violation-query") {
		return "queries"
	}
	if strings.HasPrefix(av, "txn-detail") || strings.HasPrefix(av, "violation-txn") {
		return "transactions"
	}
	if strings.HasPrefix(av, "lock-detail") || strings.HasPrefix(av, "violation-lock") {
		return "locks"
	}
	if strings.HasPrefix(av, "table-detail") {
		return "tables"
	}
	if strings.HasPrefix(av, "slow-detail") {
		return "slow"
	}
	if strings.HasPrefix(av, "maintenance-") {
		return "maintenance"
	}
	if strings.HasPrefix(av, "rule-form") || strings.HasPrefix(av, "delete-confirm") {
		return "rules"
	}
	return av
}

func (a *App) updateTabBar() {
	parent := a.parentView()
	inDetail := parent != a.activeView

	var parts []string
	for _, name := range a.viewOrder {
		if _, ok := a.viewMap[name]; !ok {
			continue
		}
		var label string
		if name == parent {
			count := 0
			if v, ok := a.viewMap[name]; ok {
				count = v.ItemCount()
			}
			if inDetail {
				// Lime green for detail pages
				label = fmt.Sprintf("[#000000:#00D700:b] %s(%d) [-:-:-]", name, count)
			} else {
				// Cyan for normal active view
				label = fmt.Sprintf("[#000000:#00D7FF:b] %s(%d) [-:-:-]", name, count)
			}
		} else {
			label = fmt.Sprintf("[#D78700] %s [-]", name)
		}
		parts = append(parts, label)
	}
	text := strings.Join(parts, "[#D78700]│[-]")
	a.tabBar.SetText(text)
}

func (a *App) updateStatus() {
	type hint struct {
		key, label string
		disabled   bool
	}
	pauseLabel := "pause"
	if a.refresher.Paused() {
		pauseLabel = "resume"
	}
	hints := []hint{{key: ":", label: "cmd"}, {key: "/", label: "filter"}, {key: "?", label: "help"}, {key: "p", label: pauseLabel}, {key: "r", label: "refresh"}}
	if a.clipMode != clipboard.Off {
		hints = append(hints, hint{key: "y", label: "copy"})
	}
	if a.explainHint() {
		hints = append(hints, hint{key: "e", label: "explain"})
	}
	switch a.activeView {
	case "queries":
		hints = append(hints, hint{"c", "cancel", a.readonly}, hint{"t", "terminate", a.readonly})
	case "transactions":
		hints = append(hints, hint{"t", "terminate", a.readonly})
	case "query-detail", "violation-query-detail":
		hints = append(hints, hint{"c", "cancel", a.readonly}, hint{"t", "terminate", a.readonly})
	case "txn-detail", "violation-txn-detail", "lock-detail", "violation-lock-detail":
		hints = append(hints, hint{"t", "terminate", a.readonly})
	case "locks":
		hints = append(hints, hint{"t", "terminate", a.readonly})
	case "rules":
		hints = append(hints, hint{key: "n", label: "new"}, hint{key: "e", label: "edit"}, hint{key: "d", label: "delete"}, hint{key: "space", label: "toggle"})
	}

	parts := make([]string, 0, len(hints))
	for _, h := range hints {
		if h.disabled {
			parts = append(parts, fmt.Sprintf("[#808080]<%s>%s (read-only)[-]", h.key, h.label))
			continue
		}
		parts = append(parts, fmt.Sprintf("[#00D7FF]<%s>[-][#808080]%s[-]", h.key, h.label))
	}

	pillBg, pillFg := "#00D7FF", "#000000"
	if a.profileColor != tcell.ColorDefault {
		pillBg, pillFg = theme.Hex(a.profileColor), theme.ContrastFg(a.profileColor)
	}
	pill := fmt.Sprintf("[%s:%s:b] %s [-:-:-]", pillFg, pillBg, a.activeView)
	// Badges follow the pill: pause state, then connection health. They
	// compose, so a paused display over a dead connection shows both.
	badges := ""
	if b := a.pauseBadge(); b != "" {
		badges = " " + b
	}
	badges += " " + a.healthBadge(a.health.Status(), time.Now())
	right := strings.Join(parts, " ")
	if f, ok := a.activeFlash(); ok {
		// A message replaces the hints until it expires (the status clock
		// repaints them); it is plain text, never parsed as tags.
		right = fmt.Sprintf("[%s]%s[-]", f.color, tview.Escape(f.msg))
	}
	a.status.SetText(fmt.Sprintf(" %s%s          %s", pill, badges, right))
}

// startServerInfoPoller refreshes the header and tab bar on the shared
// refresher; server stats are not part of the activity snapshot.
func (a *App) startServerInfoPoller(ctx context.Context) {
	ticker := a.refresher.NewTicker(0)
	go func() {
		defer ticker.Stop()
		for {
			a.fetchServerInfo()
			a.refreshGuards()
			a.app.QueueUpdateDraw(func() {
				a.updateHeader()
				a.updateTabBar()
			})
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
}

// consumeSnapshots handles the per-snapshot work that is not tied to a view:
// query history and rules evaluation each run exactly once per snapshot,
// however many views are subscribed.
func (a *App) consumeSnapshots(ctx context.Context) {
	snaps, unsubscribe := a.poller.Subscribe()
	go func() {
		defer unsubscribe()
		for {
			select {
			case snap, ok := <-snaps:
				if !ok {
					return
				}
				a.recordHistory(snap)
				a.snapshots.Set(snap) // the rule editor's live preview
				a.evaluateRules(ctx, snap)
			case <-ctx.Done():
				return
			}
		}
	}()
}

// recordHistory feeds the shared query history. A failed fetch records nothing
// for that resource.
func (a *App) recordHistory(snap snapshot.Snapshot) {
	if snap.QueriesErr == nil {
		a.queryHistory.RecordAll(snap.Queries)
	}
	if snap.TransactionsErr == nil {
		a.queryHistory.RecordTransactions(snap.Transactions)
	}
}

// refreshGuards keeps the role list the kill guards read up to date. It queries
// the database, so it runs off the UI goroutine.
func (a *App) refreshGuards() {
	if a.guards != nil {
		a.guards.Refresh(context.Background())
	}
}

func (a *App) evaluateRules(ctx context.Context, snap snapshot.Snapshot) {
	a.mu.Lock()
	engine := a.engine
	a.mu.Unlock()
	if engine == nil {
		return
	}
	engine.Evaluate(ctx, snap)
}

// fetchServerInfo reads the header's server stats. On failure the header keeps
// its last values and the failure is reported as source "server-info".
func (a *App) fetchServerInfo() {
	ctx, cancel := context.WithTimeout(context.Background(), snapshot.DefaultFetchTimeout)
	defer cancel()
	info, stats, conns, err := a.readServerInfo(ctx)
	a.health.Report("server-info", err)
	if err != nil {
		return
	}

	var total, active, idle, idleTxn int
	for _, c := range conns {
		total += c.Count
		switch c.State {
		case "active":
			active += c.Count
		case "idle":
			idle += c.Count
		case "idle in transaction", "idle in transaction (aborted)":
			idleTxn += c.Count
		}
	}

	ver := info.Version
	if idx := strings.Index(ver, ","); idx > 0 {
		ver = strings.TrimSpace(ver[:idx])
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.serverVersion = ver
	a.serverUptime = info.Uptime
	a.connCount = total
	a.connMax = info.MaxConnections
	a.activeConns = active
	a.idleConns = idle
	a.idleTxnConns = idleTxn
	a.cacheHitRatio = stats.CacheHitRatio

	now := time.Now()
	xactTotal := stats.XactCommit + stats.XactRollback
	if !a.prevTime.IsZero() && xactTotal > a.prevXactTotal {
		elapsed := now.Sub(a.prevTime).Seconds()
		if elapsed > 0 {
			a.tps = int64(float64(xactTotal-a.prevXactTotal) / elapsed)
		}
	}
	a.prevXactTotal = xactTotal
	a.prevTime = now
}

func (a *App) readServerInfo(ctx context.Context) (*db.ServerInfo, *db.DatabaseStats, []db.ConnectionGroup, error) {
	info, err := a.db.GetServerInfo(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	stats, err := a.db.GetDatabaseStats(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	conns, err := a.db.GetConnections(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return info, stats, conns, nil
}

func (a *App) wireNavigation() {
	// Queries: Enter -> Query Detail (no transaction history — that's for :txn)
	if qv, ok := a.viewMap["queries"].(*views.Queries); ok {
		qv.Table().SetSelectedFunc(func(row, col int) {
			if q, ok := qv.SelectedQuery(); ok {
				detail := views.NewQueryDetailView(q, a.db, a.display, nil, a.app, a.engine, a.killer, a.showDetail)
				a.showDetail("query-detail", detail)
			}
		})
	}

	// Connections: Enter -> switch to queries view with user filter
	if cv, ok := a.viewMap["sessions"].(*views.Connections); ok {
		cv.Table().SetSelectedFunc(func(row, col int) {
			if user, ok := cv.SelectedUser(); ok {
				a.switchView("queries")
				a.applyFilter(user)
			}
		})
	}

	// Transactions: Enter -> Transaction Detail
	if tv, ok := a.viewMap["transactions"].(*views.Transactions); ok {
		tv.Table().SetSelectedFunc(func(row, col int) {
			if t, ok := tv.SelectedTransaction(); ok {
				detail := views.NewTransactionDetailView(t, a.db, a.display, a.queryHistory, a.app, a.engine, a.killer, a.showDetail)
				a.showDetail("txn-detail", detail)
			}
		})
	}

	// Locks: Enter -> Lock Detail
	if lv, ok := a.viewMap["locks"].(*views.Locks); ok {
		lv.Table().SetSelectedFunc(func(row, col int) {
			if l, ok := lv.SelectedLock(); ok {
				detail := views.NewLockDetailView(l, a.killer)
				a.showDetail("lock-detail", detail)
			}
		})
	}

	// Blocking tree: Enter -> the session's own detail. A waiter opens the lock
	// that holds it up (it shows both statements); a root opens its
	// transaction, or its query when it has none. No kill keys here.
	if bv, ok := a.viewMap["blocking"].(*views.Blocking); ok {
		bv.SetOnSelect(func(t views.BlockingTarget) {
			switch {
			case t.Node.Link != nil:
				a.showDetail("lock-detail", views.NewLockDetailView(*t.Node.Link, a.killer))
			case t.Txn != nil:
				a.showDetail("txn-detail", views.NewTransactionDetailView(*t.Txn, a.db, a.display, a.queryHistory, a.app, a.engine, a.killer, a.showDetail))
			case t.Query != nil:
				a.showDetail("query-detail", views.NewQueryDetailView(*t.Query, a.db, a.display, nil, a.app, a.engine, a.killer, a.showDetail))
			}
		})
	}

	// Rules: Enter -> violations filtered by rule; n/e/d/space -> manage rules.
	if rv, ok := a.viewMap["rules"].(*views.Rules); ok {
		rv.Table().SetSelectedFunc(func(_, _ int) {
			if name, ok := rv.SelectedRule(); ok {
				a.switchView("violations")
				a.applyFilter(name)
			}
		})
		rv.Table().SetInputCapture(func(evt *tcell.EventKey) *tcell.EventKey {
			if evt.Key() != tcell.KeyRune {
				return evt
			}
			switch evt.Rune() {
			case 'n':
				a.showRuleForm(nil)
				return nil
			case 'e':
				if r, ok := a.selectedRuleConfig(rv); ok {
					a.showRuleForm(&r)
				}
				return nil
			case 'd':
				if name, ok := rv.SelectedRule(); ok {
					a.showDeleteConfirm(name)
				}
				return nil
			case ' ':
				if name, ok := rv.SelectedRule(); ok {
					a.toggleRule(name)
				}
				return nil
			}
			return evt
		})
	}

	// Violations: Enter -> Resource detail for the violated PID
	if vv, ok := a.viewMap["violations"].(*views.Violations); ok {
		vv.SetOnSelect(func(v rules.Violation) { a.showViolationDetail(v) })
	}

	// Slow queries: Enter -> statement detail
	if sv, ok := a.viewMap["slow"].(*views.SlowQueries); ok {
		sv.Table().SetSelectedFunc(func(row, col int) {
			if q, ok := sv.SelectedQuery(); ok {
				a.showDetail("slow-detail", views.NewSlowQueryDetailView(q, a.app, time.Now()))
			}
		})
	}

	// Databases: Enter -> queries filtered to that database. Roles: Enter ->
	// queries filtered to that role. Both only filter; nothing is changed.
	if dv, ok := a.viewMap["databases"].(*views.Databases); ok {
		dv.Table().SetSelectedFunc(func(row, col int) {
			if name, ok := dv.SelectedDatabase(); ok {
				a.switchView("queries")
				a.applyFilter(name)
			}
		})
	}
	if rv, ok := a.viewMap["roles"].(*views.Roles); ok {
		rv.Table().SetSelectedFunc(func(row, col int) {
			if name, ok := rv.SelectedRole(); ok {
				a.switchView("queries")
				a.applyFilter(name)
			}
		})
	}

	// Maintenance: Enter on a table -> Table Detail
	if mv, ok := a.viewMap["maintenance"].(*views.Maintenance); ok {
		mv.OnSelectTable(func(schema, name string) {
			a.showDetail("maintenance-table-detail", views.NewTableDetailView(schema, name, a.db, a.app))
		})
	}

	// Tables: Enter -> Table Detail
	if tv, ok := a.viewMap["tables"].(*views.Tables); ok {
		tv.Table().SetSelectedFunc(func(row, col int) {
			if t, ok := tv.SelectedTable(); ok {
				detail := views.NewTableDetailView(t.Schema, t.Name, a.db, a.app)
				a.showDetail("table-detail", detail)
			}
		})
	}
}

// helpLines is the help screen content, one entry per row.
func helpLines() []string {
	k := "[#00D7FF]"
	d := "[#D0D0D0]"
	h := "[#D78700]"
	r := "[-]"

	lines := []string{
		"",
		h + "  Navigation" + r,
		fmt.Sprintf("    %s←/→%s  %sCycle tabs%s", k, r, d, r),
		fmt.Sprintf("    %sEnter%s  %sOpen detail view%s", k, r, d, r),
		fmt.Sprintf("    %sEsc%s    %sBack / close%s", k, r, d, r),
		"",
		h + "  Detail Views" + r,
		fmt.Sprintf("    %sTab%s        %sNext pane%s", k, r, d, r),
		fmt.Sprintf("    %sShift+Tab%s  %sPrevious pane%s", k, r, d, r),
		"",
		h + "  Commands" + r,
		fmt.Sprintf("    %s:%s      %sCommand prompt (type a view name)%s", k, r, d, r),
		fmt.Sprintf("    %s:slow%s  %sStatements from pg_stat_statements (also :statements)%s", k, r, d, r),
		fmt.Sprintf("    %s:db%s    %sDatabases, with sizes (also :databases)%s", k, r, d, r),
		fmt.Sprintf("    %s:blocking%s %sTree of root blockers and who waits behind them (also :tree, :blockers)%s", k, r, d, r),
		fmt.Sprintf("    %s:roles%s %sRoles and their privileges%s", k, r, d, r),
		fmt.Sprintf("    %s:repl%s  %sReplication: standbys, slots, lag, retained WAL (also :replication, :wal)%s", k, r, d, r),
		fmt.Sprintf("    %s:vacuum%s %sMaintenance: vacuum progress, XID age, xmin holders, dead tuples (also :maintenance, :bloat, :maint)%s", k, r, d, r),
		fmt.Sprintf("    %s/%s      %sFilter rows%s", k, r, d, r),
		fmt.Sprintf("    %s?%s      %sThis help (h also works)%s", k, r, d, r),
		fmt.Sprintf("    %sq%s      %sQuit%s", k, r, d, r),
		"",
		h + "  Refresh" + r,
		fmt.Sprintf("    %sp%s      %sPause / resume the display (rules keep running)%s", k, r, d, r),
		fmt.Sprintf("    %sr%s      %sRefresh once, even while paused%s", k, r, d, r),
		"",
		h + "  Copy" + r,
		fmt.Sprintf("    %sy%s      %sCopy the SQL (query, statement, transaction) or the row%s", k, r, d, r),
		fmt.Sprintf("    %sY%s      %sCopy the whole row or page as Key: value lines%s", k, r, d, r),
		"",
		h + "  Explain" + r,
		fmt.Sprintf("    %se%s      %sPlan the statement (EXPLAIN, never ANALYZE): queries,%s", k, r, d, r),
		fmt.Sprintf("           %stransactions, slow statements and their pages. y copies the plan%s", d, r),
		"",
		h + "  Cancel / Terminate" + r,
		fmt.Sprintf("    %sc%s      %sCancel the selected query (session stays)%s", k, r, d, r),
		fmt.Sprintf("    %st%s      %sTerminate the selected session (if unchanged)%s", k, r, d, r),
		fmt.Sprintf("    %sEnter%s  %sOn a violation, fire its action%s", k, r, d, r),
		fmt.Sprintf("    %sEach asks first: %sy%s%s confirms, %sn%s%s or %sEsc%s%s dismiss.%s", d, k, r, d, k, r, d, k, r, d, r),
		fmt.Sprintf("    %sEnter presses the focused button (No).%s", d, r),
		fmt.Sprintf("    %sProtected roles and apps, and tusk's own%s", d, r),
		fmt.Sprintf("    %ssessions, are refused. %sconfirm_kills: false%s", d, k, r),
		fmt.Sprintf("    %sin a profile skips the prompt.%s", d, r),
		"",
		h + "  Slow / Databases / Roles Views" + r,
		fmt.Sprintf("    %sEnter%s  %sSlow: full statement. Databases, Roles: that database's or role's queries%s", k, r, d, r),
		"",
		h + "  Replication View" + r,
		fmt.Sprintf("    %sPrimary%s  %sone row per standby, then slots sorted by retained WAL; inactive slots are highlighted%s", k, r, d, r),
		fmt.Sprintf("    %sStandby%s  %sreceiver status, received vs replayed WAL, replay delay and pause state%s", k, r, d, r),
		"",
		h + "  Maintenance View" + r,
		fmt.Sprintf("    %sRunning%s  %svacuum, analyze, create index and cluster with progress; autovacuum to prevent wraparound is red%s", k, r, d, r),
		fmt.Sprintf("    %sXID age%s  %sdatabases and tables against autovacuum_freeze_max_age and the 2^31 limit (yellow at 50%%, red at 80%%)%s", k, r, d, r),
		fmt.Sprintf("    %sHolders%s  %sthe oldest xmin: open transaction, prepared transaction, slot or standby feedback%s", k, r, d, r),
		fmt.Sprintf("    %sEnter%s    %son a table: open it. Tab / Shift+Tab move between panes; read-only%s", k, r, d, r),
		"",
		h + "  Blocking View" + r,
		fmt.Sprintf("    %sEnter%s  %sRoot: its transaction or query. Waiter: the lock holding it up%s", k, r, d, r),
		fmt.Sprintf("    %s/%s      %sFilter keeps matching sessions and the blockers above them%s", k, r, d, r),
		"",
		h + "  Rules View" + r,
		fmt.Sprintf("    %sn%s      %sNew rule%s", k, r, d, r),
		fmt.Sprintf("    %se%s      %sEdit selected rule%s", k, r, d, r),
		fmt.Sprintf("    %sd%s      %sDelete selected rule%s", k, r, d, r),
		fmt.Sprintf("    %sSpace%s  %sToggle enabled/disabled%s", k, r, d, r),
		"",
		h + "  Sorting (in table views)" + r,
		fmt.Sprintf("    %sShift+Column Key%s  %sSort by column (see column headers)%s", k, r, d, r),
		"",
		fmt.Sprintf("    %sPress Esc, ? or h to close%s", "[#808080]", r),
		"",
	}
	return lines
}

// toggleHelp opens the help page, or closes it if it is already showing.
func (a *App) toggleHelp() {
	if a.activeView == helpPage {
		a.popDetail(helpPage)
		return
	}
	a.showHelp()
}

func (a *App) showHelp() {
	help := tview.NewTextView().
		SetDynamicColors(true).
		SetTextAlign(tview.AlignLeft)
	help.SetBackgroundColor(tcell.ColorDefault)
	help.SetBorder(true).
		SetBorderColor(theme.ColorBorder).
		SetTitle(" Help ").
		SetTitleColor(theme.ColorLogo)

	lines := helpLines()
	help.SetText(strings.Join(lines, "\n"))

	// Center the help panel
	modal := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().
			AddItem(nil, 0, 1, false).
			AddItem(help, 60, 0, true).
			AddItem(nil, 0, 1, false),
			len(lines)+2, 0, true).
		AddItem(nil, 0, 1, false)
	modal.SetBackgroundColor(tcell.ColorDefault)

	a.showDetail(helpPage, modal)
}

// rulesEditable reports whether the current session can edit rules — it needs
// a loaded config and a real profile (the positional-URL path uses "cli", which
// has no config-backed profile to persist to).
func (a *App) rulesEditable() bool {
	return a.config != nil && a.profile != "" && a.profile != "cli"
}

// selectedRuleConfig returns the RuleConfig backing the currently selected row
// in the rules view, looked up from the config profile.
func (a *App) selectedRuleConfig(rv *views.Rules) (rules.RuleConfig, bool) {
	name, ok := rv.SelectedRule()
	if !ok || a.config == nil {
		return rules.RuleConfig{}, false
	}
	profile, err := a.config.ResolveProfile(a.profile)
	if err != nil {
		return rules.RuleConfig{}, false
	}
	for _, r := range profile.Rules {
		if r.Name == name {
			return r, true
		}
	}
	return rules.RuleConfig{}, false
}

// showMessage displays a dismissable modal (used for errors and guards).
func (a *App) showMessage(title, msg string) {
	modal := tview.NewModal().
		SetText(fmt.Sprintf("%s\n\n%s", title, msg)).
		AddButtons([]string{"OK"}).
		SetDoneFunc(func(_ int, _ string) { a.popDetail("message-detail") })
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail("message-detail", modal)
}

// popDetail removes a detail/modal page and returns to the previous view,
// mirroring the Esc handler's stack management.
func (a *App) popDetail(name string) {
	a.removeDetail(name)
	if len(a.viewStack) > 0 {
		prev := a.viewStack[len(a.viewStack)-1]
		a.viewStack = a.viewStack[:len(a.viewStack)-1]
		a.activeView = prev
		a.switchView(prev)
	}
}

// showRuleForm opens the rule editor. existing is nil for a new rule.
func (a *App) showRuleForm(existing *rules.RuleConfig) {
	if !a.rulesEditable() {
		a.showMessage("Editing unavailable",
			"Rule editing requires a config profile.\nLaunch tusk with -P <profile> and a ~/.config/tusk/config.yaml.")
		return
	}
	form := views.NewRuleForm(a.app, a.readonly, existing, func(cfg rules.RuleConfig) {
		if a.saveRule(cfg, existing) {
			a.popDetail("rule-form-detail")
		}
	}, func() {
		a.popDetail("rule-form-detail")
	}, views.WithSnapshots(a.snapshots))
	a.showDetail("rule-form-detail", form)
}

// saveRule persists a new or edited rule and hot-swaps the engine. It returns
// true on success; on failure it shows an error modal and leaves the form open.
func (a *App) saveRule(cfg rules.RuleConfig, existing *rules.RuleConfig) bool {
	profile, err := a.config.ResolveProfile(a.profile)
	if err != nil {
		a.showMessage("Error", err.Error())
		return false
	}

	newRules := make([]rules.RuleConfig, len(profile.Rules))
	copy(newRules, profile.Rules)

	if existing == nil {
		for _, r := range newRules {
			if r.Name == cfg.Name {
				a.showMessage("Duplicate rule", fmt.Sprintf("A rule named %q already exists.", cfg.Name))
				return false
			}
		}
		newRules = append(newRules, cfg)
	} else {
		// Reject a rename that collides with a different existing rule.
		if cfg.Name != existing.Name {
			for _, r := range newRules {
				if r.Name == cfg.Name {
					a.showMessage("Duplicate rule", fmt.Sprintf("A rule named %q already exists.", cfg.Name))
					return false
				}
			}
		}
		found := false
		for i, r := range newRules {
			if r.Name == existing.Name {
				newRules[i] = cfg
				found = true
				break
			}
		}
		if !found {
			newRules = append(newRules, cfg)
		}
	}

	if err := config.SaveProfileRules(a.profile, newRules); err != nil {
		a.showMessage("Save failed", err.Error())
		return false
	}
	profile.Rules = newRules
	a.config.Profiles[a.profile] = profile
	a.recompileAndSwap()
	return true
}

// deleteRule removes a rule by name, persists, and hot-swaps the engine.
func (a *App) deleteRule(name string) {
	if !a.rulesEditable() {
		return
	}
	profile, err := a.config.ResolveProfile(a.profile)
	if err != nil {
		a.showMessage("Error", err.Error())
		return
	}
	newRules := make([]rules.RuleConfig, 0, len(profile.Rules))
	for _, r := range profile.Rules {
		if r.Name != name {
			newRules = append(newRules, r)
		}
	}
	if err := config.SaveProfileRules(a.profile, newRules); err != nil {
		a.showMessage("Save failed", err.Error())
		return
	}
	profile.Rules = newRules
	a.config.Profiles[a.profile] = profile
	a.recompileAndSwap()
}

// toggleRule flips the enabled state of a rule by name, persists, and hot-swaps.
func (a *App) toggleRule(name string) {
	if !a.rulesEditable() {
		a.showMessage("Editing unavailable",
			"Rule editing requires a config profile.\nLaunch tusk with -P <profile> and a ~/.config/tusk/config.yaml.")
		return
	}
	profile, err := a.config.ResolveProfile(a.profile)
	if err != nil {
		a.showMessage("Error", err.Error())
		return
	}
	newRules := make([]rules.RuleConfig, len(profile.Rules))
	copy(newRules, profile.Rules)
	for i := range newRules {
		if newRules[i].Name == name {
			// Enabled defaults to true when unset.
			cur := newRules[i].Enabled == nil || *newRules[i].Enabled
			next := !cur
			newRules[i].Enabled = &next
			break
		}
	}
	if err := config.SaveProfileRules(a.profile, newRules); err != nil {
		a.showMessage("Save failed", err.Error())
		return
	}
	profile.Rules = newRules
	a.config.Profiles[a.profile] = profile
	a.recompileAndSwap()
}

// recompileAndSwap rebuilds the engine's rules from the current config profile.
// If no engine existed yet (profile previously had zero rules), it creates one
// and wires it into the views that render engine state.
func (a *App) recompileAndSwap() {
	profile, err := a.config.ResolveProfile(a.profile)
	if err != nil {
		return
	}
	compiled, err := rules.BuildRules(profile.Rules, a.readonly)
	if err != nil {
		a.showMessage("Rule error", err.Error())
		return
	}
	if a.engine == nil {
		safety, err := profile.Safety()
		if err != nil {
			a.showMessage("Config error", err.Error())
			return
		}
		engine := rules.NewEngine(compiled, a.db, rules.EngineOptions(safety, a.readonly)...)
		a.mu.Lock()
		a.engine = engine
		a.mu.Unlock()
		log.Print("tusk: ", safety.Summary())
		if qv, ok := a.viewMap["queries"].(*views.Queries); ok {
			qv.SetEngine(a.engine)
		}
		if tv, ok := a.viewMap["transactions"].(*views.Transactions); ok {
			tv.SetEngine(a.engine)
		}
		if rv, ok := a.viewMap["rules"].(*views.Rules); ok {
			rv.SetEngine(a.engine)
		}
		if vv, ok := a.viewMap["violations"].(*views.Violations); ok {
			vv.SetEngine(a.engine)
		}
		return
	}
	a.engine.UpdateRules(compiled)
}

// showDeleteConfirm asks for confirmation before deleting a rule.
func (a *App) showDeleteConfirm(name string) {
	if !a.rulesEditable() {
		return
	}
	modal := tview.NewModal().
		SetText(fmt.Sprintf("Delete rule '%s'?", name)).
		AddButtons([]string{"Cancel", "Delete"}).
		SetDoneFunc(func(_ int, label string) {
			a.popDetail("delete-confirm-detail")
			if label == "Delete" {
				a.deleteRule(name)
			}
		})
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail("delete-confirm-detail", modal)
}

// stopDetail stops the named detail page's background refresh, if it has one.
func (a *App) stopDetail(name string) {
	if stop := a.detailStops[name]; stop != nil {
		stop()
	}
}

// removeDetail stops and removes a detail page.
func (a *App) removeDetail(name string) {
	a.stopDetail(name)
	delete(a.detailStops, name)
	a.pages.RemovePage(name)
}

// closeDetails removes every open detail page and drops them from the
// navigation stack, leaving only top-level views.
func (a *App) closeDetails() {
	for name := range a.detailStops {
		a.removeDetail(name)
	}
	a.viewStack = slices.DeleteFunc(a.viewStack, func(n string) bool {
		_, ok := a.viewMap[n]
		return !ok
	})
}

func (a *App) showDetail(name string, detail tview.Primitive) {
	// A page of the same name is replaced; stop the old one's refresh first.
	a.stopDetail(name)
	var stop func()
	if d, ok := detail.(interface{ Stop() }); ok {
		stop = d.Stop
	}
	a.detailStops[name] = stop
	a.pages.AddPage(name, detail, true, true)
	a.viewStack = append(a.viewStack, a.activeView)
	a.activeView = name
	a.app.SetFocus(detail)
	a.updateTabBar()
	a.updateStatus()
}

func (a *App) showViolationDetail(v rules.Violation) {
	snap, _ := a.display.Latest()
	switch v.ResourceType {
	case rules.ResourceQuery:
		if snap.QueriesErr == nil {
			for _, q := range snap.Queries {
				if q.ID().Equal(v.Target.Backend) && q.QueryStart.Equal(v.Target.Start) {
					detail := views.NewQueryDetailView(q, a.db, a.display, nil, a.app, a.engine, a.killer, a.showDetail)
					a.showDetail("violation-query-detail", detail)
					return
				}
			}
		}
		if v.QuerySnap != nil {
			q := *v.QuerySnap
			q.State = "completed"
			detail := views.NewQueryDetailView(q, a.db, a.display, nil, a.app, a.engine, a.killer, a.showDetail)
			a.showDetail("violation-query-detail", detail)
		}
	case rules.ResourceTransaction:
		if snap.TransactionsErr == nil {
			for _, t := range snap.Transactions {
				if t.ID().Equal(v.Target.Backend) && t.XactStart.Equal(v.Target.Start) {
					detail := views.NewTransactionDetailView(t, a.db, a.display, a.queryHistory, a.app, a.engine, a.killer, a.showDetail)
					a.showDetail("violation-txn-detail", detail)
					return
				}
			}
		}
		if v.TransactionSnap != nil {
			t := *v.TransactionSnap
			t.State = "completed"
			detail := views.NewTransactionDetailView(t, a.db, a.display, a.queryHistory, a.app, a.engine, a.killer, a.showDetail)
			a.showDetail("violation-txn-detail", detail)
		}
	case rules.ResourceLock:
		if snap.LocksErr == nil {
			for _, l := range snap.Locks {
				if l.BlockedID().Equal(v.Target.Backend) {
					detail := views.NewLockDetailView(l, a.killer)
					a.showDetail("violation-lock-detail", detail)
					return
				}
			}
		}
		if v.LockSnap != nil {
			detail := views.NewLockDetailView(*v.LockSnap, a.killer)
			a.showDetail("violation-lock-detail", detail)
		}
	}
}

// Run starts the shared snapshot poller and its consumers, then blocks in the
// TUI event loop. Everything stops when the TUI exits.
func (a *App) Run() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a.consumeSnapshots(ctx)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		a.poller.Run(ctx)
	}()
	displayDone := make(chan struct{})
	go func() {
		defer close(displayDone)
		a.display.Run(ctx)
	}()
	// Wait for an in-flight fetch so none outlives the caller's db.Close.
	defer func() {
		cancel()
		<-pollDone
		<-displayDone
	}()
	a.startServerInfoPoller(ctx)
	a.startCapabilityCheck()
	a.startStatusClock(ctx)

	if w := a.takeColorWarning(); w != "" {
		// Queued from a goroutine: QueueUpdate blocks until the loop runs.
		go a.app.QueueUpdate(func() { a.showMessage("Invalid profile color", w) })
	}

	a.app.SetRoot(a.layout, true)
	return a.app.Run()
}

// startStatusClock repaints the badges once a second while the display is
// paused or the connection is unhealthy, so the data ages keep counting and a
// state change shows within a second. While healthy and running nothing
// changes, so it does not redraw. It only redraws; it never fetches.
func (a *App) startStatusClock(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		lastBadge := ""
		for {
			select {
			case <-t.C:
				badge := a.healthBadge(a.health.Status(), time.Now())
				expired := a.flashExpired()
				if a.refresher.Paused() || badge != lastBadge || expired {
					lastBadge = badge
					a.app.QueueUpdateDraw(func() {
						a.updateStatus()
						a.updateHeader()
					})
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}
