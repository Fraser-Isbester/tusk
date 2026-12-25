package views

import (
	"context"
	"fmt"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// killTimeout bounds one signal. The pool's statement_timeout is 5s; this also
// covers waiting for a connection.
const killTimeout = 10 * time.Second

// Signaler is what a Killer sends signals with. *db.DB implements it.
type Signaler interface {
	CancelQueryByID(ctx context.Context, t db.Target) error
	TerminateBackendByID(ctx context.Context, t db.Target) error
	ReadOnly() bool
}

// SignalGuards are the safety guards a kill must pass. *rules.Guards implements
// it, which is the same check manual rule actions use.
type SignalGuards interface {
	Check(rules.Subject) *rules.Refusal
	SignalGuard() db.Guard
}

// KillHost is the application around a Killer.
type KillHost interface {
	// ShowModal puts p on top of the current view and focuses it.
	ShowModal(p tview.Primitive)
	// CloseModal removes it and restores the previous focus.
	CloseModal()
	// Flash shows msg in the status area. UI goroutine only.
	Flash(msg string)
	// Post runs f on the UI goroutine. It must not be called from there.
	Post(f func())
}

// settleAfter is how long, without a dialog, a new request is held after one
// finished: the list the next key would act on has not refreshed yet, and a key
// held down would otherwise walk down the rows signaling each in turn.
const settleAfter = time.Second

// Killer takes cancel and terminate requests from every view and runs them the
// same way: refuse in the UI where the profile forbids it, confirm, send off
// the UI goroutine with a timeout, and report. One request is in flight at a
// time. All methods except the ones it calls on its own goroutine must be
// called on the UI goroutine.
type Killer struct {
	sig      Signaler
	guards   SignalGuards
	host     KillHost
	confirm  bool
	active   *Confirm // the open confirmation, if any
	inflight bool     // a signal has been sent and its outcome not yet shown
	settle   time.Time
	now      func() time.Time
	// afterSignal, if set, runs when a signal's outcome is in, so the lists
	// can refresh instead of waiting for the next poll.
	afterSignal func()
}

// NewKiller creates a Killer. With confirm false requests skip the dialog (the
// confirm_kills: false profile setting); the guards and the identity check
// still apply.
func NewKiller(sig Signaler, guards SignalGuards, host KillHost, confirm bool) *Killer {
	return &Killer{sig: sig, guards: guards, host: host, confirm: confirm, now: time.Now}
}

// SetAfterSignal sets f to run (on the UI goroutine) after each signal's
// outcome is known, e.g. to refresh the activity snapshot.
func (k *Killer) SetAfterSignal(f func()) { k.afterSignal = f }

// Confirming reports whether a confirmation is open.
func (k *Killer) Confirming() bool { return k.active != nil }

// busy returns why a new request must wait, or "".
func (k *Killer) busy() string {
	switch {
	case k.inflight:
		return "a cancel or terminate is still in progress; wait for its result"
	case !k.confirm && k.now().Before(k.settle):
		return "another session was just signaled; wait for the list to refresh"
	}
	return ""
}

// sent marks the start of a signal; finished is its end, on the UI goroutine.
func (k *Killer) sent() { k.inflight = true }
func (k *Killer) finished() {
	k.inflight = false
	k.settle = k.now().Add(settleAfter)
	if k.afterSignal != nil {
		k.afterSignal()
	}
}

// Request starts a cancel or terminate. done is called on the UI goroutine
// with the outcome (including a refusal, which is also flashed) but not when
// the user dismisses the dialog.
func (k *Killer) Request(req KillRequest, done func(KillOutcome)) {
	if k.active != nil {
		return
	}
	show := func(o KillOutcome) {
		k.host.Flash(sanitize(o.Message))
		if done != nil {
			done(o)
		}
	}
	refuse := func(msg string) { show(KillOutcome{Kind: KillRefused, Message: msg}) }
	if msg := k.busy(); msg != "" {
		refuse(msg)
		return
	}
	if msg := k.gate(&req); msg != "" {
		if k.sig.ReadOnly() {
			show(KillOutcome{Kind: KillReadOnly, Message: msg})
			return
		}
		refuse(msg)
		return
	}
	k.begin(req, func() {
		k.sent()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
			defer cancel()
			out := Classify(req, k.send(ctx, req))
			k.host.Post(func() {
				k.finished()
				show(out)
			})
		}()
	}, refuse)
}

// RequestAction is Request for a rule's manual action, which goes through the
// engine so the violation's event log records it. run performs it and returns
// the message to show; it runs off the UI goroutine. refused, if set, is told
// of a refusal made here, before the engine saw the request, so it can be
// logged on the violation. The engine has its own guards and read-only
// handling, so in a read-only profile run is called at once, with no dialog,
// and refuses.
func (k *Killer) RequestAction(req KillRequest, run func() string, done func(msg string), refused func(msg string)) {
	if k.active != nil {
		return
	}
	show := func(msg string) {
		k.host.Flash(sanitize(msg))
		if done != nil {
			done(msg)
		}
	}
	refuse := func(msg string) {
		if refused != nil {
			refused(msg)
		}
		show(msg)
	}
	fire := func() {
		k.sent()
		go func() {
			msg := run()
			k.host.Post(func() {
				k.finished()
				show(msg)
			})
		}()
	}
	if msg := k.busy(); msg != "" {
		show(msg)
		return
	}
	if k.sig.ReadOnly() {
		fire()
		return
	}
	if msg := k.gate(&req); msg != "" {
		refuse(msg)
		return
	}
	k.begin(req, fire, refuse)
}

// gate returns why req may not be sent, or "" and then sets the signal-time
// guard on its target. It reads cached role data only, so it never blocks.
func (k *Killer) gate(req *KillRequest) string {
	pid := req.Target.Backend.PID
	switch {
	case k.sig.ReadOnly():
		return ReadOnlyMessage
	case !req.Target.Known():
		return unverifiable(pid).Error()
	}
	if r := k.guards.Check(req.Subject.guardSubject()); r != nil {
		return fmt.Sprintf("PID %d not signaled: %s", pid, r.Message())
	}
	// Checked again by the database in the same statement as the signal, along
	// with the application_name the checks above were made against.
	g := k.guards.SignalGuard()
	app := req.Subject.App
	g.ExpectApp = &app
	req.Target.Guard = g
	return ""
}

// begin opens the confirmation for req, or fires at once when confirmations are
// off. The dialog holds req as captured here. On yes the guards are checked
// once more, with whatever the cached roles say by now, before anything is sent.
func (k *Killer) begin(req KillRequest, fire func(), refuse func(string)) {
	if !k.confirm {
		fire()
		return
	}
	c := NewConfirm(req)
	var text *tview.TextView
	frame, text := newConfirmDialog(c, func(ev *tcell.EventKey) {
		switch c.Handle(ev) {
		case ConfirmYes:
			k.close()
			if r := k.guards.Check(req.Subject.guardSubject()); r != nil {
				refuse(fmt.Sprintf("PID %d not signaled: %s", req.Target.Backend.PID, r.Message()))
				return
			}
			fire()
		case ConfirmNo:
			k.close()
		default:
			text.SetText(c.Text())
		}
	})
	k.active = c
	k.host.ShowModal(frame)
}

func (k *Killer) close() {
	k.active = nil
	k.host.CloseModal()
}

// send delivers req's target as it was captured; there is no other lookup.
// Only cancel and terminate are signals; a rule's other actions go through the
// engine (RequestAction) and are never sent from here.
func (k *Killer) send(ctx context.Context, req KillRequest) error {
	switch req.Action {
	case KillTerminate:
		return k.sig.TerminateBackendByID(ctx, req.Target)
	case KillCancel:
		return k.sig.CancelQueryByID(ctx, req.Target)
	}
	return fmt.Errorf("PID %d not signaled: %s is not a signal", req.Target.Backend.PID, req.Action)
}
