package rules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fraser-isbester/tusk/internal/db"
)

const (
	// DefaultMaxActionsPerTick and DefaultMaxActionsPerMinute apply when a
	// profile does not set its own caps.
	DefaultMaxActionsPerTick   = 5
	DefaultMaxActionsPerMinute = 30

	// clientBackend is the only pg_stat_activity.backend_type a rule may
	// cancel or terminate. A parallel worker is deliberately excluded:
	// signaling its leader (a client backend) stops the workers too.
	clientBackend = "client backend"

	// ownAppName is the application_name of tusk's own pool connections.
	ownAppName = "tusk"

	roleRefreshEvery   = time.Minute
	roleUnknownRefresh = 10 * time.Second // forced refresh after an unlisted role was seen
	roleMaxStale       = 5 * time.Minute  // a cache older than this is not trusted
	maxActionsWindow   = time.Minute

	guardReadOnly     = "readonly"
	guardBackendType  = "backend_type"
	guardSuperusers   = "protect.superusers"
	guardReplication  = "protect.replication"
	guardSelf         = "protect.self"
	guardUsers        = "protect.users"
	guardApps         = "protect.apps"
	guardRoleLookup   = "role_lookup"
	guardMaxPerTick   = "max_actions_per_tick"
	guardMaxPerMinute = "max_actions_per_minute"

	blockedMessageFmt    = "action skipped: blocked by guard %s: %s"
	wouldBlockMessageFmt = "dry-run: would be blocked by guard %s: %s"
)

// ProtectConfig is the YAML form of a profile's protect: block. Unset booleans
// take their default (true).
type ProtectConfig struct {
	Superusers  *bool    `yaml:"superusers,omitempty"`
	Replication *bool    `yaml:"replication,omitempty"`
	Self        *bool    `yaml:"self,omitempty"`
	Users       []string `yaml:"users,omitempty"`
	Apps        []string `yaml:"apps,omitempty"`
}

// Safety is the resolved blast-radius configuration of an engine.
type Safety struct {
	Superusers  bool
	Replication bool
	Users       []string // exact role names
	Apps        []string // application_name patterns; `*` matches any run of characters
	// Caps across all rules; 0 means unlimited.
	MaxActionsPerTick   int
	MaxActionsPerMinute int
}

// DefaultSafety is what applies when a profile has no protect: block or caps.
func DefaultSafety() Safety {
	return Safety{
		Superusers:          true,
		Replication:         true,
		MaxActionsPerTick:   DefaultMaxActionsPerTick,
		MaxActionsPerMinute: DefaultMaxActionsPerMinute,
	}
}

// NewSafety resolves a profile's protect: block and caps, applying defaults
// for whatever is unset and rejecting values that cannot work.
func NewSafety(p *ProtectConfig, perTick, perMinute *int) (Safety, error) {
	s := DefaultSafety()
	if p != nil {
		if p.Self != nil && !*p.Self {
			return Safety{}, errors.New("protect.self cannot be disabled")
		}
		if p.Superusers != nil {
			s.Superusers = *p.Superusers
		}
		if p.Replication != nil {
			s.Replication = *p.Replication
		}
		for _, u := range p.Users {
			if u == "" {
				return Safety{}, errors.New("protect.users: empty role name")
			}
			if strings.ContainsAny(u, "*?[") {
				return Safety{}, fmt.Errorf("protect.users: %q has a glob character, but roles are matched exactly (patterns are only supported in protect.apps, with *)", u)
			}
		}
		for _, a := range p.Apps {
			if a == "" {
				return Safety{}, errors.New("protect.apps: empty pattern")
			}
		}
		s.Users = slices.Clone(p.Users)
		s.Apps = slices.Clone(p.Apps)
	}
	if perTick != nil {
		if *perTick < 0 {
			return Safety{}, fmt.Errorf("max_actions_per_tick must be >= 0, got %d", *perTick)
		}
		s.MaxActionsPerTick = *perTick
	}
	if perMinute != nil {
		if *perMinute < 0 {
			return Safety{}, fmt.Errorf("max_actions_per_minute must be >= 0, got %d", *perMinute)
		}
		s.MaxActionsPerMinute = *perMinute
	}
	return s, nil
}

// Summary lists the active protections for a startup log line.
func (s Safety) Summary() string {
	limit := func(n int) string {
		if n == 0 {
			return "unlimited"
		}
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("safety: only %q sessions are signaled; protected: self=true superusers=%t replication=%t users=%q apps=%q; max_actions_per_tick=%s max_actions_per_minute=%s",
		clientBackend, s.Superusers, s.Replication, s.Users, s.Apps, limit(s.MaxActionsPerTick), limit(s.MaxActionsPerMinute))
}

// Directory is what the guards need to know about the server. *db.DB
// implements it.
type Directory interface {
	// RoleAttributes returns every role's superuser and replication flags.
	RoleAttributes(ctx context.Context) ([]db.RoleAttr, error)
	// OwnBackend reports whether pid is one of tusk's own connections.
	OwnBackend(pid int) bool
}

var errNoDirectory = errors.New("no role directory configured")

// Subject is the session an action would signal.
type Subject struct {
	PID         int
	BackendType string
	User        string
	App         string
}

// block says which guard stopped an action and why.
type block struct{ guard, detail string }

func (b block) skipMessage() string   { return fmt.Sprintf(blockedMessageFmt, b.guard, b.detail) }
func (b block) dryRunMessage() string { return fmt.Sprintf(wouldBlockMessageFmt, b.guard, b.detail) }

// readOnlyBlock is the refusal of a cancel or terminate in a read-only profile.
func readOnlyBlock() block {
	return block{guardReadOnly, "the profile is read-only; cancel and terminate are never sent (log actions still run)"}
}

// signals reports whether an action name sends a signal to a backend. The
// guards never apply to anything else (log).
func signals(action string) bool { return action == "cancel" || action == "terminate" }

// matchGlob matches s against pattern, where `*` matches any run of
// characters (including none) and everything else is literal.
func matchGlob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last)
}

// roleCache holds pg_roles attributes, refreshed on an interval rather than
// on every tick.
type roleCache struct {
	mu      sync.Mutex
	dir     Directory
	now     func() time.Time
	byName  map[string]db.RoleAttr
	fetched time.Time
	loaded  bool
	lastErr error
	unknown bool // a session of a role missing from the cache was seen
}

// refresh reloads the roles when the cache is empty or due. A failed reload
// keeps the old cache, which lookup stops trusting after roleMaxStale.
func (c *roleCache) refresh(ctx context.Context, timeout time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	age := now.Sub(c.fetched)
	if c.loaded && age < roleRefreshEvery && (!c.unknown || age < roleUnknownRefresh) {
		return
	}
	if c.dir == nil {
		c.lastErr = errNoDirectory
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	roles, err := c.dir.RoleAttributes(ctx)
	if err != nil {
		c.lastErr = err
		return
	}
	c.byName = make(map[string]db.RoleAttr, len(roles))
	for _, r := range roles {
		c.byName[r.Name] = r
	}
	c.fetched, c.loaded, c.lastErr, c.unknown = now, true, nil, false
}

// lookup returns the role's attributes, or an error when the cache cannot be
// trusted (never loaded, or too old after failed refreshes) or the role is not
// in it.
func (c *roleCache) lookup(name string) (db.RoleAttr, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded || c.now().Sub(c.fetched) > roleMaxStale {
		err := c.lastErr
		if err == nil {
			err = errors.New("not loaded")
		}
		return db.RoleAttr{}, fmt.Errorf("role attributes unavailable: %w", err)
	}
	r, ok := c.byName[name]
	if !ok {
		c.unknown = true
		return db.RoleAttr{}, fmt.Errorf("role %q is not in the cached pg_roles list (it will be reloaded)", name)
	}
	return r, nil
}

// Guards applies a profile's safety guards to individual sessions. The engine
// uses it for rule actions; the TUI uses the same code to refuse a kill before
// offering a confirmation, so the two cannot drift.
type Guards struct {
	smu     sync.RWMutex // guards safety, which Engine.Reload replaces
	safety  Safety
	dir     Directory
	roles   *roleCache
	timeout time.Duration
}

// NewGuards creates the guards for a profile's safety limits. dir supplies
// role attributes and tusk's own backends (usually the *db.DB); with a nil dir
// the role guards refuse everything, as in the engine.
func NewGuards(s Safety, dir Directory) *Guards {
	return newGuards(s, dir, time.Now, actionTimeout)
}

func newGuards(s Safety, dir Directory, now func() time.Time, timeout time.Duration) *Guards {
	return &Guards{safety: s, dir: dir, roles: &roleCache{dir: dir, now: now}, timeout: timeout}
}

// limits returns the current safety settings.
func (g *Guards) limits() Safety {
	g.smu.RLock()
	defer g.smu.RUnlock()
	return g.safety
}

// setSafety replaces the limits. The role cache and its history are kept.
func (g *Guards) setSafety(s Safety) {
	g.smu.Lock()
	g.safety = s
	g.smu.Unlock()
}

func (g *Guards) needsRoles() bool {
	s := g.limits()
	return s.Superusers || s.Replication
}

// Refresh reloads the role attributes when they are due. It queries the
// database, so call it off the UI goroutine (Check never does).
func (g *Guards) Refresh(ctx context.Context) {
	if g.needsRoles() {
		g.roles.refresh(ctx, g.timeout)
	}
}

// Refusal says which guard stops a cancel or terminate and why.
type Refusal struct {
	Guard  string // e.g. "protect.superusers", "protect.self", "backend_type"
	Detail string
}

// Message is the one-line form for the status area.
func (r Refusal) Message() string { return fmt.Sprintf("blocked by guard %s: %s", r.Guard, r.Detail) }

// Check returns the guard that refuses to signal s, or nil. It only reads
// cached role attributes (see Refresh), so it is safe on the UI goroutine; an
// empty or stale cache is a refusal, never a pass.
func (g *Guards) Check(s Subject) *Refusal {
	b := g.check(s)
	if b == nil {
		return nil
	}
	return &Refusal{Guard: b.guard, Detail: b.detail}
}

// SignalGuard is the guard to put on a db.Target, so the database re-checks
// the session's role and backend type atomically with the signal.
func (g *Guards) SignalGuard() db.Guard {
	s := g.limits()
	return db.Guard{
		ClientBackendOnly: true,
		NotSuperuser:      s.Superusers,
		NotReplication:    s.Replication,
	}
}

// GuardedRefusal names the guard behind a signal-time refusal from the database.
func GuardedRefusal(ge *db.GuardedError) Refusal {
	b := guardedBlock(ge)
	return Refusal{Guard: b.guard, Detail: b.detail}
}

// Subject returns the session the violation's action would signal.
func (v Violation) Subject() Subject { return subjectOf(v) }

// check returns the guard that stops a cancel/terminate of subj, or nil.
func (g *Guards) check(subj Subject) *block {
	safety := g.limits()
	if subj.BackendType != clientBackend {
		if subj.BackendType == "" {
			// Hidden from roles without pg_read_all_stats, like start times.
			return &block{guardBackendType, fmt.Sprintf("backend type of PID %d is unknown (hidden from the monitoring role; grant it pg_read_all_stats or pg_monitor)", subj.PID)}
		}
		bt := subj.BackendType
		return &block{guardBackendType, fmt.Sprintf("PID %d is backend type %q; only %q sessions may be signaled", subj.PID, bt, clientBackend)}
	}
	if subj.App == ownAppName || (g.dir != nil && g.dir.OwnBackend(subj.PID)) {
		return &block{guardSelf, fmt.Sprintf("PID %d is one of tusk's own connections", subj.PID)}
	}
	if slices.Contains(safety.Users, subj.User) {
		return &block{guardUsers, fmt.Sprintf("role %q is listed in protect.users", subj.User)}
	}
	for _, pat := range safety.Apps {
		if matchGlob(pat, subj.App) {
			return &block{guardApps, fmt.Sprintf("application_name %q matches protect.apps pattern %q", subj.App, pat)}
		}
	}
	if safety.Superusers || safety.Replication {
		attr, err := g.roles.lookup(subj.User)
		if err != nil {
			return &block{guardRoleLookup, fmt.Sprintf("cannot check protected roles for PID %d: %v", subj.PID, err)}
		}
		if safety.Superusers && attr.Superuser {
			return &block{guardSuperusers, fmt.Sprintf("role %q is a superuser", subj.User)}
		}
		if safety.Replication && attr.Replication {
			return &block{guardReplication, fmt.Sprintf("role %q has the replication attribute", subj.User)}
		}
	}
	return nil
}

// guardedBlock names the guard behind a signal-time refusal from the database.
func guardedBlock(g *db.GuardedError) block {
	switch g.Reason {
	case "backend_type":
		return block{guardBackendType, fmt.Sprintf("PID %d is not a client backend (checked when signaling)", g.PID)}
	case "superuser":
		return block{guardSuperusers, fmt.Sprintf("the role of PID %d is a superuser (checked when signaling)", g.PID)}
	case "app_changed":
		return block{guardApps, fmt.Sprintf("the application_name of PID %d changed since it was checked against protect.apps and protect.self (checked when signaling)", g.PID)}
	case "replication":
		return block{guardReplication, fmt.Sprintf("the role of PID %d has the replication attribute (checked when signaling)", g.PID)}
	}
	return block{guardRoleLookup, fmt.Sprintf("the role of PID %d could not be identified (checked when signaling)", g.PID)}
}

// subjectOf is the session a violation's action would signal. For a lock
// violation that is the blocked backend, matching the violation's target.
func subjectOf(v Violation) Subject {
	switch {
	case v.QuerySnap != nil:
		q := v.QuerySnap
		return Subject{q.PID, q.BackendType, q.User, q.App}
	case v.TransactionSnap != nil:
		t := v.TransactionSnap
		return Subject{t.PID, t.BackendType, t.User, t.App}
	case v.LockSnap != nil:
		l := v.LockSnap
		return Subject{l.BlockedPID, l.BlockedBackendType, l.BlockedUser, l.BlockedApp}
	}
	return Subject{PID: v.Target.Backend.PID}
}

// actionWindow counts executed actions over a sliding minute.
type actionWindow struct {
	mu    sync.Mutex
	times []time.Time
}

func (w *actionWindow) count(now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prune(now)
	return len(w.times)
}

func (w *actionWindow) add(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prune(now)
	w.times = append(w.times, now)
}

func (w *actionWindow) prune(now time.Time) {
	cutoff := now.Add(-maxActionsWindow)
	i := 0
	for i < len(w.times) && !w.times[i].After(cutoff) {
		i++
	}
	w.times = w.times[i:]
}
