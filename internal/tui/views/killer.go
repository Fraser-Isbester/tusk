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

// Killer takes cancel and terminate requests from every view and runs them the
// same way: refuse in the UI where the profile forbids it, confirm, send off
// the UI goroutine with a timeout, and report. All methods except the ones it
// calls on its own goroutine must be called on the UI goroutine.
type Killer struct {
	sig     Signaler
	guards  SignalGuards
	host    KillHost
	confirm bool
	active  *Confirm // the open confirmation, if any
}

// NewKiller creates a Killer. With confirm false requests skip the dialog (the
// confirm_kills: false profile setting); the guards and the identity check
// still apply.
func NewKiller(sig Signaler, guards SignalGuards, host KillHost, confirm bool) *Killer {
	return &Killer{sig: sig, guards: guards, host: host, confirm: confirm}
}

// Confirming reports whether a confirmation is open.
func (k *Killer) Confirming() bool { return k.active != nil }

// Request starts a cancel or terminate. done is called on the UI goroutine
// with the outcome (including a refusal, which is also flashed) but not when
// the user dismisses the dialog.
func (k *Killer) Request(req KillRequest, done func(KillOutcome)) {
	if k.active != nil {
		return
	}
	finish := func(o KillOutcome) {
		k.host.Flash(o.Message)
		if done != nil {
			done(o)
		}
	}
	if msg := k.gate(&req); msg != "" {
		kind := KillRefused
		if k.sig.ReadOnly() {
			kind = KillReadOnly
		}
		finish(KillOutcome{Kind: kind, Message: msg})
		return
	}
	k.begin(req, func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
			defer cancel()
			out := Classify(req, k.send(ctx, req))
			k.host.Post(func() { finish(out) })
		}()
	})
}

// RequestAction is Request for a rule's manual action, which goes through the
// engine so the violation's event log records it. run performs it and returns
// the message to show; it runs off the UI goroutine. The engine has its own
// guards and read-only handling, so in a read-only profile run is called at
// once, with no dialog, and refuses.
func (k *Killer) RequestAction(req KillRequest, run func() string, done func(msg string)) {
	if k.active != nil {
		return
	}
	finish := func(msg string) {
		k.host.Flash(msg)
		if done != nil {
			done(msg)
		}
	}
	fire := func() {
		go func() {
			msg := run()
			k.host.Post(func() { finish(msg) })
		}()
	}
	if k.sig.ReadOnly() {
		fire()
		return
	}
	if msg := k.gate(&req); msg != "" {
		finish(msg)
		return
	}
	k.begin(req, fire)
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
	// Checked again by the database in the same statement as the signal.
	req.Target.Guard = k.guards.SignalGuard()
	return ""
}

// begin opens the confirmation for req, or fires at once when confirmations are
// off. The dialog holds req as captured here.
func (k *Killer) begin(req KillRequest, fire func()) {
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
func (k *Killer) send(ctx context.Context, req KillRequest) error {
	if req.Action == KillTerminate {
		return k.sig.TerminateBackendByID(ctx, req.Target)
	}
	return k.sig.CancelQueryByID(ctx, req.Target)
}
