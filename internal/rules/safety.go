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

// subject is the session an action would signal.
type subject struct {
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

func (e *Engine) needsRoles() bool { return e.safety.Superusers || e.safety.Replication }

// check returns the guard that stops a cancel/terminate of subj, or nil.
func (e *Engine) check(subj subject) *block {
	if subj.BackendType != clientBackend {
		if subj.BackendType == "" {
			// Hidden from roles without pg_read_all_stats, like start times.
			return &block{guardBackendType, fmt.Sprintf("backend type of PID %d is unknown (hidden from the monitoring role; grant it pg_read_all_stats or pg_monitor)", subj.PID)}
		}
		bt := subj.BackendType
		return &block{guardBackendType, fmt.Sprintf("PID %d is backend type %q; only %q sessions may be signaled", subj.PID, bt, clientBackend)}
	}
	if subj.App == ownAppName || (e.dir != nil && e.dir.OwnBackend(subj.PID)) {
		return &block{guardSelf, fmt.Sprintf("PID %d is one of tusk's own connections", subj.PID)}
	}
	if slices.Contains(e.safety.Users, subj.User) {
		return &block{guardUsers, fmt.Sprintf("role %q is listed in protect.users", subj.User)}
	}
	for _, pat := range e.safety.Apps {
		if matchGlob(pat, subj.App) {
			return &block{guardApps, fmt.Sprintf("application_name %q matches protect.apps pattern %q", subj.App, pat)}
		}
	}
	if e.needsRoles() {
		attr, err := e.roles.lookup(subj.User)
		if err != nil {
			return &block{guardRoleLookup, fmt.Sprintf("cannot check protected roles for PID %d: %v", subj.PID, err)}
		}
		if e.safety.Superusers && attr.Superuser {
			return &block{guardSuperusers, fmt.Sprintf("role %q is a superuser", subj.User)}
		}
		if e.safety.Replication && attr.Replication {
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
	case "replication":
		return block{guardReplication, fmt.Sprintf("the role of PID %d has the replication attribute (checked when signaling)", g.PID)}
	}
	return block{guardRoleLookup, fmt.Sprintf("the role of PID %d could not be identified (checked when signaling)", g.PID)}
}

// subjectOf is the session a violation's action would signal. For a lock
// violation that is the blocked backend, matching the violation's target.
func subjectOf(v Violation) subject {
	switch {
	case v.QuerySnap != nil:
		q := v.QuerySnap
		return subject{q.PID, q.BackendType, q.User, q.App}
	case v.TransactionSnap != nil:
		t := v.TransactionSnap
		return subject{t.PID, t.BackendType, t.User, t.App}
	case v.LockSnap != nil:
		l := v.LockSnap
		return subject{l.BlockedPID, l.BlockedBackendType, l.BlockedUser, l.BlockedApp}
	}
	return subject{PID: v.Target.Backend.PID}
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
