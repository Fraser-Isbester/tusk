package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
	"github.com/fraser-isbester/tusk/internal/tui/refresh"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// Switching profile or database replaces the whole session.
//
// The sequence, all of it driven from the UI goroutine except the connection
// attempt itself:
//
//  1. beginSwitch starts the attempt in a goroutine and shows a cancellable
//     "connecting" modal. The old session keeps running underneath.
//  2. On failure (or Esc) the modal closes and nothing else changed: the old
//     session, its views and its engine are untouched. A failure is shown
//     classified, via internal/health.
//  3. On success swap stops every view and detail page, drops every page (a
//     confirmation dialog included), binds the new session (new views, engine,
//     refresher, health), resets navigation to the default view, and only then
//     hands the old session to a background goroutine that waits for its
//     in-flight fetches and closes it: engine and poller first, then the
//     pool, then the tunnel.
//
// Nothing of the old session is carried over: not its engine or violations,
// not a pending manual action or dialog, not its pause state, history or
// header numbers.

// connectingPage is the "connecting" modal.
const connectingPage = "connecting-detail"

// defaultView is where a switch lands.
const defaultView = "queries"

// sessionRuntime is the UI-side goroutines of one session: the display relay,
// the header poller and the status clock. They are stopped when the session is
// replaced. Goroutines that read the data source (display, header fetches)
// are tracked so the old pool is not closed under them; goroutines blocked on
// the event loop (QueueUpdateDraw) are deliberately not waited for, since the
// waiter may be the event loop.
type sessionRuntime struct {
	cancel context.CancelFunc

	mu      sync.Mutex
	stopped bool
	fetches sync.WaitGroup
}

// begin registers one tracked unit of work; false once the runtime stopped.
func (r *sessionRuntime) begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.fetches.Add(1)
	return true
}

func (r *sessionRuntime) end() { r.fetches.Done() }

// stop cancels the runtime's context. It never blocks.
func (r *sessionRuntime) stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	r.cancel()
}

// stopAndWait cancels the runtime and waits for its tracked work.
func (r *sessionRuntime) stopAndWait() {
	if r == nil {
		return
	}
	r.stop()
	r.fetches.Wait()
}

// startRuntime starts the UI-side goroutines for the bound session.
func (a *App) startRuntime() {
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // cancel is stored on the runtime and called by stop
	rt := &sessionRuntime{cancel: cancel}
	a.rt = rt

	a.mu.Lock()
	gen := a.gen
	a.mu.Unlock()
	display, refresher, tracker, src := a.display, a.refresher, a.health, a.db
	guards, previews, poller := a.guards, a.snapshots, a.poller

	if rt.begin() {
		go func() {
			defer rt.end()
			display.Run(ctx)
		}()
	}
	if rt.begin() {
		// The rule editor's live preview reads the latest snapshot.
		snaps, unsubscribe := poller.Subscribe()
		go func() {
			defer rt.end()
			defer unsubscribe()
			for {
				select {
				case snap, ok := <-snaps:
					if !ok {
						return
					}
					previews.Set(snap)
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	a.startServerInfoPoller(ctx, rt, refresher, tracker, src, guards, gen)
	a.startStatusClock(ctx, refresher, tracker)
	a.startCapabilityCheck(ctx, src, gen)
}

// startServerInfoPoller refreshes the header and tab bar on the shared
// refresher; server stats are not part of the activity snapshot. Everything it
// uses belongs to one session and is passed in, never read from the App.
func (a *App) startServerInfoPoller(ctx context.Context, rt *sessionRuntime, refresher *refresh.Refresher,
	tracker *health.Tracker, src db.Source, guards *rules.Guards, gen uint64) {
	ticker := refresher.NewTicker(0)
	go func() {
		defer ticker.Stop()
		for {
			if !rt.begin() {
				return
			}
			a.fetchServerInfo(src, tracker, gen)
			// Keep the role list the kill guards read current.
			if guards != nil {
				guards.Refresh(ctx)
			}
			rt.end()
			a.ui.QueueUpdateDraw(func() {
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

// startStatusClock repaints the badges once a second while the display is
// paused or the connection is unhealthy, so the data ages keep counting and a
// state change shows within a second. While healthy and running nothing
// changes, so it does not redraw. It only redraws; it never fetches.
func (a *App) startStatusClock(ctx context.Context, refresher *refresh.Refresher, tracker *health.Tracker) {
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		lastBadge := ""
		for {
			select {
			case <-t.C:
				badge := a.healthBadge(tracker.Status(), time.Now())
				expired := a.flashExpired()
				if refresher.Paused() || badge != lastBadge || expired {
					lastBadge = badge
					a.ui.QueueUpdateDraw(func() {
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

// switchAttempt is one connection attempt.
type switchAttempt struct {
	cancel  context.CancelFunc
	claimed atomic.Bool // whoever sets it first owns the session the attempt built
}

func (sw *switchAttempt) claim() bool { return sw.claimed.CompareAndSwap(false, true) }

// currentProfile is the profile the session runs, as the config now has it: a
// rule edited since startup is in the config, not in the session's copy.
func (a *App) currentProfile() session.Spec {
	spec := session.Spec{Name: a.profile, Profile: a.sess.Profile}
	if a.config != nil {
		if p, ok := a.config.Profiles[a.profile]; ok {
			spec.Profile = p
		}
	}
	return spec
}

// switchProfile moves to the configured profile name.
func (a *App) switchProfile(name string) {
	if a.sess.Demo {
		a.showMessage("Not available", "Switching profiles is not available in demo mode.")
		return
	}
	if a.config == nil || len(a.config.Profiles) == 0 {
		a.showMessage("No profiles", "No profiles are configured.\nAdd some to ~/.config/tusk/config.yaml.")
		return
	}
	resolved, ok := a.resolveProfileName(name)
	if !ok {
		a.flashStatus(fmt.Sprintf("no profile %q", name), flashErr)
		return
	}
	if resolved == a.profile {
		a.flashStatus(fmt.Sprintf("already on profile %s", resolved), flashWarn)
		return
	}
	a.beginSwitch(session.Spec{Name: resolved, Profile: a.config.Profiles[resolved]}, fmt.Sprintf("profile %s", resolved))
}

// resolveProfileName accepts an exact name, a case-insensitive one, or a
// prefix that names exactly one profile.
func (a *App) resolveProfileName(name string) (string, bool) {
	names := a.config.ProfileNames()
	if slices.Contains(names, name) {
		return name, true
	}
	var matches []string
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return n, true
		}
		if matchesPrefix(n, name) {
			matches = append(matches, n)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}

// switchDatabase reconnects to another database on the same server with the
// same credentials. The profile, and so its rules, readonly flag and tunnel,
// stay: the rules are written for the profile, so its engine restarts against
// the new database (with an empty violation store) and the header names the
// database.
func (a *App) switchDatabase(name string) {
	if a.sess.Demo {
		a.showMessage("Not available", "Switching databases is not available in demo mode.")
		return
	}
	if name == a.sess.Database {
		a.flashStatus(fmt.Sprintf("already connected to %s", name), flashWarn)
		return
	}
	spec := a.currentProfile()
	spec.Database = name
	a.beginSwitch(spec, fmt.Sprintf("database %s", name))
}

// beginSwitch starts connecting to spec and shows the cancellable modal. The
// old session is untouched until the attempt succeeds.
func (a *App) beginSwitch(spec session.Spec, what string) {
	if a.switching != nil {
		a.flashStatus("already connecting: Esc cancels", flashWarn)
		return
	}
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // cancel is stored on the attempt and called by cancelSwitch or shutdown
	sw := &switchAttempt{cancel: cancel}
	a.switching = sw
	a.showConnecting(what)

	open := a.open
	go func() {
		next, err := open(ctx, spec)
		applied := make(chan struct{})
		go func() {
			defer close(applied)
			// QueueUpdateDraw blocks until the event loop runs the update,
			// which it never does once the loop has stopped.
			a.ui.QueueUpdateDraw(func() { a.finishSwitch(sw, next, err) })
		}()
		select {
		case <-applied:
		case <-a.quit:
			if next != nil && sw.claim() {
				_ = next.Close()
			}
		}
	}()
}

// showConnecting is the modal shown while a switch connects.
func (a *App) showConnecting(what string) {
	modal := tview.NewModal().
		SetText(fmt.Sprintf("Connecting to %s…\n\nEsc cancels. The current connection stays open until this succeeds.", what)).
		AddButtons([]string{"Cancel"}).
		SetDoneFunc(func(_ int, _ string) { a.cancelSwitch() })
	modal.SetBackgroundColor(tcell.ColorDefault)
	a.showDetail(connectingPage, modal)
}

// cancelSwitch abandons the attempt in flight. The attempt's goroutine ends
// when its connection does and releases whatever it built.
func (a *App) cancelSwitch() {
	sw := a.switching
	if sw == nil {
		return
	}
	a.switching = nil
	sw.cancel()
	a.closeModal(connectingPage)
	a.flashStatus("switch canceled", flashWarn)
}

// closeModal removes a modal page wherever it is in the navigation stack,
// returning to the view beneath it when it is the one showing.
func (a *App) closeModal(name string) {
	if a.activeView == name {
		a.popDetail(name)
		return
	}
	a.removeDetail(name)
	a.viewStack = slices.DeleteFunc(a.viewStack, func(n string) bool { return n == name })
}

// finishSwitch is the attempt's result, delivered on the UI goroutine.
func (a *App) finishSwitch(sw *switchAttempt, next *session.Session, err error) {
	if !sw.claim() {
		return // the event loop was already stopping; the attempt released next
	}
	if a.switching != sw {
		// Canceled while the connection was in its last moments: discard it.
		if next != nil {
			a.closeInBackground(next, nil)
		}
		return
	}
	a.switching = nil
	a.closeModal(connectingPage)
	if err != nil {
		a.showSwitchError(err)
		return
	}
	a.swap(next)
}

// showSwitchError says why a switch failed: the health classification first,
// then the (redacted) detail.
func (a *App) showSwitchError(err error) {
	var invalid *session.InvalidProfileError
	if errors.As(err, &invalid) {
		a.showMessage("Switch failed", health.Sanitize(err.Error(), 300))
		return
	}
	p := health.Classify(err)
	headline := strings.TrimSuffix(p.Message, " (retrying)")
	msg := headline
	if p.Kind != health.KindOther {
		if detail := health.Sanitize(err.Error(), 200); detail != "" && detail != headline {
			msg += "\n\n" + detail
		}
	}
	a.showMessage("Switch failed", msg+"\n\nThe current connection is unchanged.")
}

// swap makes next the session, dismissing everything bound to the old one.
func (a *App) swap(next *session.Session) {
	old, oldRT := a.sess, a.rt

	// Anything open belongs to the old session: the command prompt and filter,
	// detail pages, modals and confirmation dialogs.
	if a.promptActive {
		a.hidePrompt()
	}
	if a.filterActive || a.filterText != "" {
		a.hideFilter()
	}
	a.closeDetails()
	for _, v := range a.viewMap {
		v.Stop()
	}
	for _, name := range a.pages.GetPageNames(false) {
		a.pages.RemovePage(name)
	}
	a.detailStops = make(map[string]func())
	a.viewStack = nil
	oldRT.stop()

	a.bind(next)
	next.Start()
	a.startRuntime()

	a.activeView = defaultView
	a.switchView(defaultView)
	a.updateHeader()
	a.updateTabBar()
	a.updateStatus()

	a.closeInBackground(old, oldRT)

	if w := a.takeColorWarning(); w != "" {
		a.showMessage("Invalid profile color", w)
	} else {
		a.flashStatus("connected to "+a.targetLabel(), flashOK)
	}
}

// closeInBackground closes s once its UI-side goroutines (if any) have
// finished their fetches. It runs off the UI goroutine because closing waits
// for in-flight statements and a tunnel's process, and because the goroutines
// being waited for may be queued on the event loop.
func (a *App) closeInBackground(s *session.Session, rt *sessionRuntime) {
	a.closeWG.Add(1)
	go func() {
		defer a.closeWG.Done()
		rt.stopAndWait()
		_ = s.Close()
	}()
}

// targetLabel names what the App is connected to: the profile and, when it
// is not the profile's own, the database.
func (a *App) targetLabel() string {
	if a.sess.Database == "" {
		return a.profile
	}
	return fmt.Sprintf("%s (%s)", a.profile, a.sess.Database)
}

// databaseLabel is the header's database chip after the profile name.
func (a *App) databaseLabel() string {
	if a.sess.Database == "" {
		return ""
	}
	return fmt.Sprintf("  [%s]db:[-] [white]%s[-]", "#D78700", tview.Escape(a.sess.Database))
}

// blockKeysWhileConnecting is the input filter while an attempt is in
// flight: Esc cancels, Ctrl-C quits, the modal's own keys work, the rest is
// swallowed so a keystroke cannot act on a view that is about to be replaced.
func (a *App) blockKeysWhileConnecting(evt *tcell.EventKey) *tcell.EventKey {
	switch evt.Key() {
	case tcell.KeyEscape:
		a.cancelSwitch()
		return nil
	case tcell.KeyCtrlC:
		a.requestQuit()
		return nil
	case tcell.KeyEnter, tcell.KeyTab, tcell.KeyBacktab, tcell.KeyLeft, tcell.KeyRight:
		return evt
	}
	return nil
}

var _ = theme.ColorLogo
