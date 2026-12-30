// Package demo is a simulated PostgreSQL server for `tusk --demo`: a
// deterministic, in-memory implementation of client.Source that the views, the
// poller and the rules engine read exactly as they read a real server.
//
// The simulation runs on a virtual clock. Nothing in it reads the wall clock or
// a global random source: its state is a function of the seed, the sequence of
// Step calls and the actions (cancel, terminate) taken on it, so two runs with
// the same inputs produce identical snapshots. Step is driven by the demo
// session at one virtual second per real second, and by specs directly.
//
// The scenario it plays (virtual seconds after the warm-up, which is part of
// New): steady API traffic throughout; a billing worker holding an open
// transaction and a lock on accounts from t=-10s, with a chain of three
// sessions blocked behind it from t=-5s on; a slow analytics query from t=-7s
// that runs for 75s; an autovacuum on orders; two standbys whose lag wobbles.
// Cancel and terminate act on the simulation: the backend disappears, and what
// was waiting on it moves on.
package demo

import (
	"math"
	"math/rand/v2"
	"sort"
	"sync"
	"time"
)

// DefaultSeed is the seed `tusk --demo` uses unless told otherwise.
const DefaultSeed = 1

// warmup is how many virtual seconds New advances before returning, so the
// first frame already has the scenario under way.
const warmup = 12

// Well-known backends of the scripted scenario.
const (
	PIDHolder  = 4301 // billing worker: idle in transaction, holds the lock
	PIDSlow    = 4201 // analytics: the slow query
	PIDWaiter1 = 4302 // blocked by the holder
	PIDWaiter2 = 4303 // blocked by waiter 1 (the chain)
	PIDWaiter3 = 4304 // blocked by the holder
	PIDVacuum  = 4401 // autovacuum worker
)

// baseTime is the default start of the virtual clock, so a bare New is
// reproducible to the timestamp. A live session anchors to the wall clock
// instead (NewAt), because the views age rows against time.Now.
var baseTime = time.Date(2026, time.January, 12, 9, 30, 0, 0, time.UTC)

// backend is one pg_stat_activity row.
type backend struct {
	pid        int
	user, app  string
	database   string
	client     string
	state      string
	start      time.Time
	query      string
	queryStart time.Time
	xactStart  time.Time // zero outside a transaction
	waitType   string
	wait       string
	blockedBy  int
	locks      int
	system     bool // an autovacuum worker, shown with no user

	// until, when set, is when an active acquired-lock statement commits.
	until time.Time
	// scripted marks the scenario's own backends, which never respawn.
	scripted bool
}

type vacuumRun struct {
	table   string
	started time.Time
	done    float64 // 0..1
}

// Sim is the simulated server. It is safe for concurrent use.
type Sim struct {
	base time.Time // where the virtual clock started
	mu   sync.Mutex
	seed int64
	rng  *rand.Rand

	tick int
	now  time.Time

	backends map[int]*backend
	retired  map[int]bool // scripted backends that were killed stay gone
	nextPID  int

	vacuum        *vacuumRun
	vacuumNext    time.Time
	lastVacuumed  map[string]time.Time
	deadBase      map[string]int64
	xactCommit    int64
	xactRollback  int64
	blksHit       int64
	blksRead      int64
	terminated    int
	canceled      int
	slowStatement map[string]int64 // calls per statement template

	// Replication lag, advanced in step so reads never consume randomness.
	lagEast, lagWest, lagLogical float64 // 0..1 positions on their wobble
}

// New returns a simulation seeded with seed, already warmed up, whose virtual
// clock starts at a fixed instant.
func New(seed int64) *Sim { return NewAt(seed, baseTime) }

// NewAt is New with the virtual clock starting at base. Everything in the
// simulation is relative to it, so two runs differing only in base differ only
// by that offset.
func NewAt(seed int64, base time.Time) *Sim {
	s := &Sim{
		base:          base,
		seed:          seed,
		rng:           rand.New(rand.NewPCG(uint64(seed), 0x7455534b44454d4f)), //nolint:gosec // G115, G404: a seeded PRNG is the point, the scenario must replay
		now:           base,
		backends:      map[int]*backend{},
		retired:       map[int]bool{},
		nextPID:       5000,
		lastVacuumed:  map[string]time.Time{},
		deadBase:      map[string]int64{},
		xactCommit:    812_440_113,
		xactRollback:  1_204_882,
		blksHit:       91_420_551_018,
		blksRead:      612_480_333,
		slowStatement: map[string]int64{},
	}
	for i, name := range []string{"orders", "order_items", "accounts", "customers", "events", "payments", "sessions", "audit_log"} {
		s.deadBase[name] = int64(1500 + 900*i)
		s.lastVacuumed[name] = base.Add(-time.Duration(40+7*i) * time.Minute)
	}
	for i := 0; i < 9; i++ {
		s.spawnWorker()
	}
	for i := 0; i < warmup; i++ {
		s.step(time.Second)
	}
	return s
}

// Seed returns the seed the simulation was created with.
func (s *Sim) Seed() int64 { return s.seed }

// Now is the simulation's virtual clock.
func (s *Sim) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

// Ticks is how many Steps have run, warm-up included.
func (s *Sim) Ticks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tick
}

// Step advances the virtual clock by d and the scenario with it.
func (s *Sim) Step(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.step(d)
}

// at is the scenario time: seconds since the end of the warm-up, negative
// during it.
func (s *Sim) at() float64 {
	return s.now.Sub(s.base).Seconds() - warmup
}

type template struct {
	app, user, query string
}

var workerTemplates = []template{
	{"api", "app", "SELECT id, status, total_cents FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT 20 /*route='/orders',controller='orders',action='index',framework='rails'*/"},
	{"api", "app", "SELECT * FROM customers WHERE id = $1 /*route='/customers/:id',controller='customers',action='show',framework='rails'*/"},
	{"api", "app", "INSERT INTO events (customer_id, kind, payload) VALUES ($1, $2, $3) /*route='/track',controller='events',action='create',framework='rails'*/"},
	{"api", "app", "UPDATE sessions SET last_seen_at = now() WHERE token = $1 /*controller='sessions',action='touch',framework='rails'*/"},
	{"worker", "app", "SELECT o.id FROM orders o JOIN order_items i ON i.order_id = o.id WHERE o.status = 'pending' LIMIT 100 /*controller='fulfillment',action='poll',framework='sidekiq'*/"},
	{"worker", "app", "INSERT INTO payments (order_id, amount_cents, provider) VALUES ($1, $2, $3) /*controller='payments',action='capture',framework='sidekiq'*/"},
	{"metrics", "monitor", "SELECT count(*) FROM pg_stat_activity WHERE state = 'active'"},
}

func (s *Sim) spawnWorker() {
	t := workerTemplates[s.rng.IntN(len(workerTemplates))]
	b := &backend{
		pid:        s.nextPID,
		user:       t.user,
		app:        t.app,
		database:   "appdb",
		client:     "10.0.1." + itoa(10+s.nextPID%40),
		state:      "idle",
		start:      s.now.Add(-time.Duration(30+s.rng.IntN(7200)) * time.Second),
		query:      t.query,
		queryStart: s.now.Add(-time.Duration(s.rng.IntN(3000)) * time.Millisecond),
	}
	s.nextPID++
	s.backends[b.pid] = b
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}

func (s *Sim) step(d time.Duration) {
	s.tick++
	s.now = s.now.Add(d)
	t := s.at()

	s.scenario(t)
	s.workers()
	s.resolveLocks()
	s.stepVacuum(d)
	s.lagEast = s.wobble(23, 0)
	s.lagWest = s.wobble(37, 2.1)
	s.lagLogical = s.wobble(61, 4.0)

	// Counters climb with a little jitter.
	secs := d.Seconds()
	s.xactCommit += int64((430 + s.rng.Float64()*60) * secs)
	s.xactRollback += int64((2 + s.rng.Float64()*2) * secs)
	s.blksHit += int64((90_000 + s.rng.Float64()*8_000) * secs)
	s.blksRead += int64((700 + s.rng.Float64()*300) * secs)
}

// scenario plays the scripted events as their time comes.
func (s *Sim) scenario(t float64) {
	spawn := func(pid int, b backend) {
		if _, ok := s.backends[pid]; ok || s.retired[pid] {
			return
		}
		b.pid = pid
		b.database = "appdb"
		b.start = s.now.Add(-time.Duration(20+pid%300) * time.Minute)
		b.scripted = true
		s.backends[pid] = &b
	}
	if t >= -10 {
		spawn(PIDHolder, backend{
			user: "billing", app: "billing-worker", client: "10.0.2.31", state: "idle in transaction",
			query:      "UPDATE accounts SET balance = balance - 25000 WHERE id = 42 /*controller='ledger',action='transfer',framework='rails'*/",
			queryStart: s.now.Add(-9 * time.Second), xactStart: s.now.Add(-10 * time.Second), locks: 5,
		})
	}
	if t >= -7 {
		spawn(PIDSlow, backend{
			user: "analyst", app: "metabase", client: "10.0.3.8", state: "active", waitType: "IO", wait: "DataFileRead",
			query:      "SELECT date_trunc('hour', e.created_at) AS hour, c.region, count(*), avg((e.payload->>'latency_ms')::numeric)\nFROM events e JOIN customers c ON c.id = e.customer_id\nWHERE e.created_at > now() - interval '30 days'\nGROUP BY 1, 2 ORDER BY 1 DESC",
			queryStart: s.now, xactStart: s.now, locks: 2,
		})
	}
	if t >= -5 {
		spawn(PIDWaiter1, backend{
			user: "app", app: "api", client: "10.0.1.14", state: "active", waitType: "Lock", wait: "transactionid", blockedBy: PIDHolder,
			query:      "UPDATE accounts SET status = 'frozen' WHERE id = 42 /*route='/accounts/:id/freeze',controller='accounts',action='freeze',framework='rails'*/",
			queryStart: s.now, xactStart: s.now, locks: 2,
		})
	}
	if t >= -3 {
		spawn(PIDWaiter2, backend{
			user: "app", app: "api", client: "10.0.1.15", state: "active", waitType: "Lock", wait: "transactionid", blockedBy: PIDWaiter1,
			query:      "UPDATE accounts SET balance = balance + 100 WHERE id = 42 /*route='/accounts/:id/credit',controller='accounts',action='credit',framework='rails'*/",
			queryStart: s.now, xactStart: s.now, locks: 2,
		})
	}
	if t >= -2 {
		spawn(PIDWaiter3, backend{
			user: "app", app: "worker", client: "10.0.1.22", state: "active", waitType: "Lock", wait: "transactionid", blockedBy: PIDHolder,
			query:      "SELECT * FROM accounts WHERE id = 42 FOR UPDATE /*controller='ledger',action='reconcile',framework='sidekiq'*/",
			queryStart: s.now, xactStart: s.now, locks: 2,
		})
	}
	// The slow query finishes after 75 seconds.
	if b, ok := s.backends[PIDSlow]; ok && b.state == "active" && s.now.Sub(b.queryStart) >= 75*time.Second {
		b.state, b.waitType, b.wait = "idle", "", ""
		b.xactStart = time.Time{}
	}
	// The vacuum starts at t=-8s.
	if t >= -8 && s.vacuum == nil && s.vacuumNext.IsZero() {
		s.vacuum = &vacuumRun{table: "orders", started: s.now}
	}
}

// workers moves the ordinary traffic along: each backend is active this
// second with some probability, running one of the usual statements.
func (s *Sim) workers() {
	pids := s.pids()
	for _, pid := range pids {
		b := s.backends[pid]
		if b.scripted || b.system {
			continue
		}
		if s.rng.Float64() < 0.38 {
			t := workerTemplates[s.rng.IntN(len(workerTemplates))]
			b.app, b.user, b.query = t.app, t.user, t.query
			b.state = "active"
			b.queryStart = s.now.Add(-time.Duration(1+s.rng.IntN(300)) * time.Millisecond)
			b.xactStart = b.queryStart
		} else {
			b.state = "idle"
			b.xactStart = time.Time{}
		}
	}
	// Keep the pool at its size: a terminated worker is replaced by a fresh
	// connection a moment later.
	workers := 0
	for _, b := range s.backends {
		if !b.scripted && !b.system {
			workers++
		}
	}
	for ; workers < 9; workers++ {
		s.spawnWorker()
	}
}

// resolveLocks lets a waiter proceed once what it waited on has gone or
// committed, and commits a statement that has had its two seconds.
func (s *Sim) resolveLocks() {
	for _, pid := range s.pids() {
		b := s.backends[pid]
		if b.blockedBy != 0 {
			// A lock is held until its transaction ends or the backend is gone.
			if blocker, ok := s.backends[b.blockedBy]; ok && !blocker.xactStart.IsZero() {
				continue
			}
			// The lock is free: run, and commit in two seconds.
			b.blockedBy, b.waitType, b.wait = 0, "", ""
			b.until = s.now.Add(2 * time.Second)
			continue
		}
		if !b.until.IsZero() && !s.now.Before(b.until) {
			b.until = time.Time{}
			b.state = "idle"
			b.xactStart = time.Time{}
		}
	}
}

func (s *Sim) stepVacuum(d time.Duration) {
	if s.vacuum == nil {
		if !s.vacuumNext.IsZero() && !s.now.Before(s.vacuumNext) {
			s.vacuum = &vacuumRun{table: "events", started: s.now}
			s.vacuumNext = time.Time{}
		}
		return
	}
	s.vacuum.done += d.Seconds() * 0.028
	if s.vacuum.done >= 1 {
		s.lastVacuumed[s.vacuum.table] = s.now
		s.deadBase[s.vacuum.table] = 120
		s.vacuum = nil
		s.vacuumNext = s.now.Add(25 * time.Second)
	}
}

// pids returns the backend ids in a stable order, so iteration never depends
// on map order.
func (s *Sim) pids() []int {
	out := make([]int, 0, len(s.backends))
	for pid := range s.backends {
		out = append(out, pid)
	}
	sort.Ints(out)
	return out
}

// wobble is a smooth oscillation in [0,1] with the given period and phase,
// plus a little noise, for lag curves.
func (s *Sim) wobble(period, phase float64) float64 {
	t := s.now.Sub(s.base).Seconds()
	v := (math.Sin(t/period*2*math.Pi+phase) + 1) / 2
	return math.Min(1, math.Max(0, v+(s.rng.Float64()-0.5)*0.06))
}
