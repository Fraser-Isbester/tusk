package views

// Cancel and terminate from the TUI. Nothing here signals a bare PID: a
// request carries the db.Target captured from the row (or pane) the user was
// looking at when the key was pressed, the confirmation shows exactly that,
// and the target is what gets sent. It is never looked up again.

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/db"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// KillAction is what a confirmed request does to its target: cancel or
// terminate, or, for a rule's manual action, any other gated action by its
// name (which the engine runs; see ViolationRequest).
type KillAction string

const (
	KillCancel    KillAction = "cancel"    // pg_cancel_backend: stop the query, keep the session
	KillTerminate KillAction = "terminate" // pg_terminate_backend: end the session
)

// KillSubject is what a confirmation shows about the session: a copy taken
// when the request was built, so the screen cannot drift from the target.
type KillSubject struct {
	PID         int
	User        string
	App         string
	Database    string
	ClientAddr  string
	State       string
	BackendType string
	// Duration is how long the query or transaction has been running, zero if
	// unknown. DurationLabel says which.
	Duration      time.Duration
	DurationLabel string
	Query         string
	// Note is one extra line of context (for example the rule behind a
	// violation, or the session a blocker is blocking).
	Note string
}

// guardSubject is the part the safety guards look at.
func (s KillSubject) guardSubject() rules.Subject {
	return rules.Subject{PID: s.PID, BackendType: s.BackendType, User: s.User, App: s.App}
}

// KillRequest is one pending cancel or terminate. Target is complete and
// verified by the database at signal time; Subject is only for display and for
// the UI-level guard check.
type KillRequest struct {
	Action  KillAction
	Target  db.Target
	Subject KillSubject
}

// finished reports whether a row describes something that is over, which a
// signal can only miss or, worse, hit something newer.
func finished(state string) bool { return state == "completed" || state == "ended" }

func notLive(pid int) error {
	return fmt.Errorf("PID %d not signaled: that entry has already finished", pid)
}

func unverifiable(pid int) error {
	return fmt.Errorf("PID %d not signaled: cannot verify its identity (monitoring role needs pg_read_all_stats)", pid)
}

// unavailable is for a row that never carried an identity (a history entry, a
// session that has run nothing): different from unverifiable, where the
// monitoring role is not allowed to see it.
func unavailable(pid int, why string) error {
	return fmt.Errorf("PID %d not signaled: no verified identity for this entry (%s)", pid, why)
}

// hiddenByPrivileges reports whether a row's blank state means the monitoring
// role may not see the session: pg_stat_activity nulls state, along with the
// start times, for other users' sessions.
func hiddenByPrivileges(state string) bool { return state == "" }

func queryIdentityErr(q db.Query) error {
	switch {
	case hiddenByPrivileges(q.State):
		return unverifiable(q.PID)
	case !db.BackendTarget(q.ID()).Known():
		return unavailable(q.PID, "it was not read from a live session")
	}
	return unavailable(q.PID, "the session has no query start recorded")
}

func querySubject(q db.Query) KillSubject {
	return KillSubject{
		PID: q.PID, User: q.User, App: q.App, Database: q.Database, ClientAddr: q.ClientAddr,
		State: q.State, BackendType: q.BackendType,
		Duration: q.Duration, DurationLabel: "Query running", Query: q.QueryText,
	}
}

func transactionSubject(t db.Transaction) KillSubject {
	return KillSubject{
		PID: t.PID, User: t.User, App: t.App, Database: t.Database, ClientAddr: t.ClientAddr,
		State: t.State, BackendType: t.BackendType,
		Duration: t.XactDuration, DurationLabel: "Transaction open", Query: t.QueryText,
	}
}

// CancelQueryRequest cancels the statement on screen, pinned to its
// query_start: if the session has moved on to another statement by the time
// the request is confirmed, nothing is sent. The error is the message to show
// when the row cannot be signaled at all.
func CancelQueryRequest(q db.Query) (KillRequest, error) {
	if finished(q.State) {
		return KillRequest{}, notLive(q.PID)
	}
	t := db.QueryTarget(q.ID(), q.QueryStart)
	if !t.Known() {
		return KillRequest{}, queryIdentityErr(q)
	}
	return KillRequest{Action: KillCancel, Target: t, Subject: querySubject(q)}, nil
}

// TerminateQueryRequest terminates the session running the statement on
// screen. It is pinned to that statement, not just to the backend: the dialog
// shows a query, so a session that has moved on to another one (another
// client's work, behind a transaction-mode pooler) is reported as gone and
// left alone.
func TerminateQueryRequest(q db.Query) (KillRequest, error) {
	if finished(q.State) {
		return KillRequest{}, notLive(q.PID)
	}
	t := db.QueryTarget(q.ID(), q.QueryStart)
	if !t.Known() {
		return KillRequest{}, queryIdentityErr(q)
	}
	return KillRequest{Action: KillTerminate, Target: t, Subject: querySubject(q)}, nil
}

// TerminateTransactionRequest terminates the session of a transaction row,
// pinned to that transaction: a session that has since begun another one
// (typical of a pooled connection) is not terminated.
func TerminateTransactionRequest(t db.Transaction) (KillRequest, error) {
	if finished(t.State) {
		return KillRequest{}, notLive(t.PID)
	}
	target := db.TransactionTarget(t.ID(), t.XactStart)
	if !target.Known() {
		switch {
		case hiddenByPrivileges(t.State):
			return KillRequest{}, unverifiable(t.PID)
		case !db.BackendTarget(t.ID()).Known():
			return KillRequest{}, unavailable(t.PID, "it was not read from a live session")
		}
		return KillRequest{}, unavailable(t.PID, "no transaction start recorded")
	}
	return KillRequest{Action: KillTerminate, Target: target, Subject: transactionSubject(t)}, nil
}

// TerminateBlockerRequest terminates the blocking session of a lock row, which
// is what t does in the locks view. It is pinned to the blocker's transaction,
// the one holding the lock: a blocker that committed and began another
// transaction (or whose backend a pooler gave to another client) is not
// terminated. A row whose transaction start is hidden is refused, never
// narrowed to the backend.
func TerminateBlockerRequest(l db.Lock) (KillRequest, error) {
	target := db.TransactionTarget(l.BlockingID(), l.BlockingXactStart)
	if !target.Known() {
		return KillRequest{}, unverifiable(l.BlockingPID)
	}
	return KillRequest{Action: KillTerminate, Target: target, Subject: KillSubject{
		PID: l.BlockingPID, User: l.BlockingUser, App: l.BlockingApp, BackendType: l.BlockingBackendType,
		Query: l.BlockingQuery,
		Note:  fmt.Sprintf("blocking PID %d (%s %s lock, waiting %s)", l.BlockedPID, l.LockType, l.Mode, formatDuration(l.WaitDuration)),
	}}, nil
}

// ViolationRequest is the request behind firing a violation's action by hand:
// the violation's own target, shown with the snapshot of the session it was
// recorded with. Whether it needs one is the engine's call (rules.Gated, as
// recorded in v.ActionGated), not the action's name, so an action the TUI does
// not know is confirmed like cancel and terminate. ok is false for an action
// that is not gated (log), which sends nothing and needs no confirmation.
func ViolationRequest(v rules.Violation) (req KillRequest, ok bool) {
	if !v.ActionGated {
		return KillRequest{}, false
	}
	action := KillAction(v.ActionName)
	s := KillSubject{PID: v.Target.Backend.PID}
	switch {
	case v.QuerySnap != nil:
		s = querySubject(*v.QuerySnap)
	case v.TransactionSnap != nil:
		s = transactionSubject(*v.TransactionSnap)
	case v.LockSnap != nil:
		l := v.LockSnap
		s = KillSubject{
			PID: l.BlockedPID, User: l.BlockedUser, App: l.BlockedApp, BackendType: l.BlockedBackendType,
			Query:         l.BlockedQuery,
			Duration:      l.WaitDuration,
			DurationLabel: "Waiting for lock",
		}
	}
	s.Note = fmt.Sprintf("rule %q (details as of the last time it matched)", v.RuleName)
	return KillRequest{Action: action, Target: v.Target, Subject: s}, true
}

// KillOutcomeKind classifies how a request ended.
type KillOutcomeKind int

const (
	KillSent            KillOutcomeKind = iota // the signal was delivered
	KillRefused                                // refused in the UI before anything was sent
	KillReadOnly                               // the profile is read-only
	KillGone                                   // the session or query is no longer the one shown
	KillIdentityUnknown                        // start times hidden from the monitoring role
	KillGuarded                                // a safety guard refused it
	KillNoPrivilege                            // Postgres refused it: insufficient privilege
	KillFailed                                 // anything else
)

// KillOutcome is the result of a request, ready for display.
type KillOutcome struct {
	Kind    KillOutcomeKind
	Message string // plain text
	Err     error
}

// OK reports whether the signal was delivered.
func (o KillOutcome) OK() bool { return o.Kind == KillSent }

// Markup is Message as tview-tagged text, colored by severity.
func (o KillOutcome) Markup() string {
	color := "#FFD700"
	switch o.Kind {
	case KillSent:
		color = "#00D700"
	case KillFailed:
		color = "#FF5F5F"
	}
	return "[" + color + "]" + tview.Escape(sanitize(o.Message)) + "[-]"
}

// Classify turns the error from a signal into an outcome. It goes by error
// identity and SQLSTATE, never by message text, which differs by server
// version and locale.
func Classify(req KillRequest, err error) KillOutcome {
	pid := req.Target.Backend.PID
	var guarded *db.GuardedError
	switch {
	case err == nil:
		if req.Action == KillTerminate {
			return KillOutcome{Kind: KillSent, Message: fmt.Sprintf("Terminated PID %d", pid)}
		}
		return KillOutcome{Kind: KillSent, Message: fmt.Sprintf("Canceled query on PID %d", pid)}
	case errors.Is(err, db.ErrReadOnly):
		return KillOutcome{Kind: KillReadOnly, Message: ReadOnlyMessage, Err: err}
	case errors.Is(err, db.ErrBackendGone):
		return KillOutcome{Kind: KillGone, Err: err,
			Message: fmt.Sprintf("PID %d not signaled: that session or query has ended", pid)}
	case errors.Is(err, db.ErrIdentityUnknown):
		return KillOutcome{Kind: KillIdentityUnknown, Err: err, Message: unverifiable(pid).Error()}
	case errors.As(err, &guarded):
		return KillOutcome{Kind: KillGuarded, Err: err,
			Message: fmt.Sprintf("PID %d not signaled: %s", pid, rules.GuardedRefusal(guarded).Message())}
	case db.IsInsufficientPrivilege(err):
		return KillOutcome{Kind: KillNoPrivilege, Err: err,
			Message: fmt.Sprintf("PID %d not signaled: insufficient privilege (the monitoring role needs pg_signal_backend, or to be a member of the session's role)", pid)}
	}
	verb := "canceling"
	if req.Action == KillTerminate {
		verb = "terminating"
	}
	return KillOutcome{Kind: KillFailed, Err: err, Message: fmt.Sprintf("Error %s PID %d: %s", verb, pid, err.Error())}
}

// sanitize makes text from the server safe to show on one line: it is
// client-controlled (application_name, query text) and may hold control
// characters, newlines, terminal escape sequences and invisible format
// characters (category Cf: bidi overrides, zero-width joiners).
func sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.Is(unicode.Cf, r):
			// Invisible, and able to make one string read as another.
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// oneLine is sanitize, cut to max runes.
func oneLine(s string, max int) string { return truncate(sanitize(s), max) }
