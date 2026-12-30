package demo

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ client.Source = (*Sim)(nil)

// Reads below never consume randomness: everything varying is computed in
// step, so looking at the simulation does not change it.

func (s *Sim) sorted() []*backend {
	out := make([]*backend, 0, len(s.backends))
	for _, pid := range s.pids() {
		out = append(out, s.backends[pid])
	}
	return out
}

func (b *backend) resource() client.ResourceBase {
	user, backendType := b.user, "client backend"
	if b.system {
		user, backendType = "(system)", "autovacuum worker"
	}
	return client.ResourceBase{
		PID: b.pid, User: user, App: b.app, Database: b.database, ClientAddr: b.client,
		State: b.state, BackendType: backendType, BackendStart: b.start,
	}
}

// GetActiveQueries lists every backend, longest-running first, as
// pg_stat_activity does.
func (s *Sim) GetActiveQueries(context.Context) ([]client.Query, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]client.Query, 0, len(s.backends)+1)
	for _, b := range s.sorted() {
		q := client.Query{
			ResourceBase:  b.resource(),
			Duration:      s.now.Sub(b.queryStart),
			QueryStart:    b.queryStart,
			WaitEventType: b.waitType,
			WaitEvent:     b.wait,
			QueryText:     b.query,
			Comment:       client.ParseSQLComment(b.query),
			BlockedBy:     b.blockedBy,
			QueryID:       int64(1_000_000 + len(b.query)*7919 + int(b.query[0])),
		}
		out = append(out, q)
	}
	if s.vacuum != nil {
		out = append(out, client.Query{
			ResourceBase: client.ResourceBase{PID: PIDVacuum, User: "(system)", Database: "appdb", State: "active", BackendStart: s.base.Add(-10 * time.Minute)},
			Duration:     s.now.Sub(s.vacuum.started), QueryStart: s.vacuum.started,
			QueryText: "autovacuum: VACUUM public." + s.vacuum.table,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Duration > out[j].Duration })
	return out, nil
}

// GetTransactions lists backends inside a transaction, oldest first.
func (s *Sim) GetTransactions(context.Context) ([]client.Transaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []client.Transaction
	for _, b := range s.sorted() {
		if b.xactStart.IsZero() {
			continue
		}
		out = append(out, client.Transaction{
			ResourceBase: b.resource(), XactStart: b.xactStart,
			XactDuration: s.now.Sub(b.xactStart), QueryDuration: s.now.Sub(b.queryStart),
			QueryText: b.query, LockCount: b.locks,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].XactStart.Before(out[j].XactStart) })
	return out, nil
}

// GetLocks lists each (waiter, blocker) pair.
func (s *Sim) GetLocks(context.Context) ([]client.Lock, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []client.Lock
	for _, b := range s.sorted() {
		if b.blockedBy == 0 {
			continue
		}
		blocker := s.backends[b.blockedBy]
		l := client.Lock{
			BlockedPID: b.pid, BlockingPID: b.blockedBy, BlockedUser: b.user, BlockedApp: b.app,
			LockType: "transactionid", Mode: "ShareLock", Relation: "",
			WaitDuration: s.now.Sub(b.queryStart), BlockedQuery: b.query,
		}
		l.BlockedStart, l.BlockedBackendType = b.start, "client backend"
		if blocker != nil {
			l.BlockingUser, l.BlockingApp, l.BlockingQuery = blocker.user, blocker.app, blocker.query
			l.BlockingStart, l.BlockingXactStart, l.BlockingBackendType = blocker.start, blocker.xactStart, "client backend"
		}
		out = append(out, l)
	}
	return out, nil
}

func (s *Sim) GetServerInfo(context.Context) (*client.ServerInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &client.ServerInfo{
		Version:        "PostgreSQL 16.4 (simulated) on x86_64-pc-linux-gnu, compiled by gcc, 64-bit",
		Uptime:         17*24*time.Hour + s.now.Sub(s.base),
		MaxConnections: 200,
	}, nil
}

func (s *Sim) GetDatabaseStats(context.Context) (*client.DatabaseStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := float64(s.blksHit + s.blksRead)
	return &client.DatabaseStats{
		XactCommit: s.xactCommit, XactRollback: s.xactRollback, BlksHit: s.blksHit, BlksRead: s.blksRead,
		CacheHitRatio: float64(s.blksHit) / total,
	}, nil
}

func (s *Sim) GetConnections(context.Context) ([]client.ConnectionGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	type key struct{ user, app, state string }
	counts := map[key]int{}
	for _, b := range s.sorted() {
		counts[key{b.user, b.app, b.state}]++
	}
	out := make([]client.ConnectionGroup, 0, len(counts))
	for k, n := range counts {
		out = append(out, client.ConnectionGroup{User: k.user, App: k.app, State: k.state, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.User+a.App+a.State < b.User+b.App+b.State
	})
	return out, nil
}

type tableSpec struct {
	name string
	size int64
	live int64
	idx  []string
}

var tableSpecs = []tableSpec{
	{"orders", 4_200 << 20, 18_400_000, []string{"orders_pkey", "orders_customer_id_idx", "orders_status_created_idx"}},
	{"order_items", 9_800 << 20, 52_900_000, []string{"order_items_pkey", "order_items_order_id_idx"}},
	{"accounts", 310 << 20, 1_200_000, []string{"accounts_pkey", "accounts_email_key"}},
	{"customers", 880 << 20, 3_900_000, []string{"customers_pkey", "customers_region_idx"}},
	{"events", 12_600 << 20, 210_000_000, []string{"events_pkey", "events_created_at_idx", "events_customer_id_idx"}},
	{"payments", 1_700 << 20, 9_100_000, []string{"payments_pkey", "payments_order_id_idx"}},
	{"sessions", 160 << 20, 740_000, []string{"sessions_pkey", "sessions_token_key"}},
	{"audit_log", 2_300 << 20, 30_000_000, []string{"audit_log_pkey"}},
}

func (s *Sim) deadTuples(name string) int64 {
	dead := s.deadBase[name] + int64(s.now.Sub(s.base).Seconds())*int64(len(name)*9)
	if s.vacuum != nil && s.vacuum.table == name {
		dead = int64(float64(dead) * (1 - s.vacuum.done))
	}
	return dead
}

func (s *Sim) GetTables(context.Context) ([]client.TableInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]client.TableInfo, 0, len(tableSpecs))
	for i, t := range tableSpecs {
		last := s.lastVacuumed[t.name]
		out = append(out, client.TableInfo{
			Schema: "public", Name: t.name, TotalSize: t.size + int64(s.tick)*8192, LiveTuples: t.live,
			DeadTuples: s.deadTuples(t.name), SeqScan: int64(120 + 40*i), IdxScan: int64(4_000_000 * (i + 1)),
			LastAutoVacuum: &last,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TotalSize > out[j].TotalSize })
	return out, nil
}

func (s *Sim) GetTableDetail(_ context.Context, schema, name string) (*client.TableDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range tableSpecs {
		if t.name != name {
			continue
		}
		last := s.lastVacuumed[name]
		analyzed := last.Add(-2 * time.Minute)
		d := &client.TableDetail{
			Schema: schema, Name: name, TotalSize: t.size, LiveTuples: t.live, DeadTuples: s.deadTuples(name),
			SeqScan: 120, IdxScan: 4_000_000, LastAutoVacuum: &last, LastAnalyze: &analyzed,
			Columns: []client.ColumnInfo{
				{Name: "id", DataType: "bigint", Default: "nextval('" + name + "_id_seq'::regclass)", IsPrimary: true},
				{Name: "customer_id", DataType: "bigint"},
				{Name: "status", DataType: "text", Nullable: true, Default: "'new'::text"},
				{Name: "created_at", DataType: "timestamp with time zone", Default: "now()"},
			},
		}
		for _, ix := range t.idx {
			d.Indexes = append(d.Indexes, client.IndexInfo{Schema: schema, Table: name, IndexName: ix, Scans: 1_000_000, TupRead: 9_000_000, TupFetch: 8_000_000, Size: t.size / 6})
		}
		return d, nil
	}
	return nil, fmt.Errorf("table %s.%s does not exist", schema, name)
}

func (s *Sim) GetIndexes(context.Context) ([]client.IndexInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []client.IndexInfo
	for i, t := range tableSpecs {
		for j, ix := range t.idx {
			out = append(out, client.IndexInfo{
				Schema: "public", Table: t.name, IndexName: ix,
				Scans: int64((i*3+j)*(i*3+j)*40_000) + int64(s.tick)*int64(j+1), TupRead: int64(i+1) * 9_000_000, TupFetch: int64(i+1) * 8_500_000,
				Size: t.size / int64(5+j),
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Scans < out[j].Scans })
	return out, nil
}

func (s *Sim) GetDatabases(context.Context) ([]client.DatabaseInfo, error) {
	return []client.DatabaseInfo{
		{Name: "analytics", Size: 88 << 30, Owner: "analyst"},
		{Name: "appdb", Size: 31 << 30, Owner: "app"},
		{Name: "postgres", Size: 8 << 20, Owner: "postgres"},
	}, nil
}

func (s *Sim) ListDatabases(context.Context) ([]string, error) {
	return []string{"analytics", "appdb", "postgres"}, nil
}

func (s *Sim) GetRoles(context.Context) ([]client.RoleInfo, error) {
	return []client.RoleInfo{
		{Name: "analyst", CanLogin: true, ConnLimit: 10},
		{Name: "app", CanLogin: true, ConnLimit: -1},
		{Name: "billing", CanLogin: true, ConnLimit: 20},
		{Name: "monitor", CanLogin: true, ConnLimit: 5},
		{Name: "postgres", IsSuperuser: true, CanCreateRole: true, CanCreateDB: true, CanLogin: true, ConnLimit: -1},
		{Name: "replicator", CanLogin: true, ConnLimit: -1},
	}, nil
}

var slowTemplates = []struct {
	query       string
	callsPerSec float64
	meanMs      float64
	rows        int64
}{
	{"SELECT date_trunc($1, e.created_at) AS hour, c.region, count(*), avg(($2::jsonb->>$3)::numeric) FROM events e JOIN customers c ON c.id = e.customer_id WHERE e.created_at > now() - $4::interval GROUP BY 1, 2", 0.02, 61_000, 1_800},
	{"SELECT o.id FROM orders o JOIN order_items i ON i.order_id = o.id WHERE o.status = $1 LIMIT $2", 14, 38, 100},
	{"UPDATE accounts SET balance = balance - $1 WHERE id = $2", 6, 22, 1},
	{"INSERT INTO events (customer_id, kind, payload) VALUES ($1, $2, $3)", 180, 0.9, 1},
	{"SELECT * FROM customers WHERE id = $1", 420, 0.12, 1},
	{"SELECT id, status, total_cents FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT $2", 260, 1.8, 20},
	{"UPDATE sessions SET last_seen_at = now() WHERE token = $1", 330, 0.4, 1},
	{"INSERT INTO payments (order_id, amount_cents, provider) VALUES ($1, $2, $3)", 22, 3.1, 1},
}

func (s *Sim) GetSlowQueries(context.Context) ([]client.SlowQuery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.now.Sub(s.base).Seconds() + 86_400
	out := make([]client.SlowQuery, 0, len(slowTemplates))
	for i, st := range slowTemplates {
		calls := int64(st.callsPerSec * t)
		total := float64(calls) * st.meanMs
		out = append(out, client.SlowQuery{
			QueryID: int64(7_000_000 + i), Query: st.query, Database: "appdb", User: "app", Calls: calls,
			TotalTime: total, MeanTime: st.meanMs, Rows: calls * st.rows,
			SharedBlksHit: calls * 40, SharedBlksRead: calls * int64(1+i), SharedBlksDirtied: calls / 3, SharedBlksWritten: calls / 9,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TotalTime > out[j].TotalTime })
	return out, nil
}

func ptr[T any](v T) *T { return &v }

func (s *Sim) GetReplication(context.Context) (*client.ReplicationStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lag := func(frac float64, maxBytes int64) int64 { return int64(frac * float64(maxBytes)) }
	ms := func(frac float64, max time.Duration) *time.Duration { return ptr(time.Duration(frac * float64(max))) }
	started := s.base.Add(-72 * time.Hour)
	east, west := s.lagEast, s.lagWest
	replica := func(pid int, app, addr string, frac float64) client.ReplicaInfo {
		replay := lag(frac, 6<<20)
		return client.ReplicaInfo{
			PID: pid, User: "replicator", App: app, ClientAddr: addr, State: "streaming", SyncState: "async", Start: &started,
			SentLagBytes: ptr(replay / 8), WriteLagBytes: ptr(replay / 6), FlushLagBytes: ptr(replay / 4), ReplayLagBytes: ptr(replay),
			WriteLag: ms(frac, 40*time.Millisecond), FlushLag: ms(frac, 90*time.Millisecond), ReplayLag: ms(frac, 1500*time.Millisecond),
			XminAge: ptr(int64(1200 + 40*s.tick)),
		}
	}
	inactive := s.base.Add(-3 * time.Hour)
	return &client.ReplicationStatus{
		Replicas: []client.ReplicaInfo{
			replica(3101, "standby-east", "10.0.4.11", east),
			replica(3102, "standby-west", "10.0.5.12", west),
		},
		Slots: []client.ReplicationSlot{
			{Name: "analytics_cdc", Type: "logical", Plugin: "pgoutput", Database: "appdb", Active: false,
				RetainedBytes: ptr(int64(3_400) << 20), WALStatus: "extended", InactiveSince: &inactive, XminAge: ptr(int64(40_000))},
			{Name: "standby_east", Type: "physical", Active: true, ActivePID: 3101, RetainedBytes: ptr(lag(east, 6<<20) + 16<<20), WALStatus: "reserved"},
			{Name: "standby_west", Type: "physical", Active: true, ActivePID: 3102, RetainedBytes: ptr(lag(west, 6<<20) + 16<<20), WALStatus: "reserved"},
		},
	}, nil
}

func (s *Sim) GetReplicationSlots(ctx context.Context) ([]client.ReplicationSlot, error) {
	r, _ := s.GetReplication(ctx)
	return r.Slots, nil
}

func (s *Sim) GetMaintenance(context.Context) (*client.MaintenanceStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const freezeMax = 200_000_000
	st := &client.MaintenanceStatus{Database: "appdb", FreezeMaxAge: freezeMax, SeesAll: true}
	if v := s.vacuum; v != nil {
		total := int64(540_000)
		done := int64(float64(total) * v.done)
		phase := "scanning heap"
		switch {
		case v.done > 0.85:
			phase = "vacuuming heap"
		case v.done > 0.70:
			phase = "vacuuming indexes"
		}
		d := s.now.Sub(v.started)
		st.Jobs = append(st.Jobs, client.MaintenanceJob{
			Kind: "VACUUM", Command: "VACUUM", PID: PIDVacuum, User: "(system)", Database: "appdb", Table: "public." + v.table,
			Phase: phase, BlocksDone: &done, BlocksTotal: &total, IndexPasses: int64(v.done * 2), Duration: &d, Autovacuum: true,
		})
	}
	st.Databases = []client.DatabaseAge{{Name: "analytics", XIDAge: 121_000_000}, {Name: "appdb", XIDAge: 46_000_000 + int64(s.tick)*300}, {Name: "postgres", XIDAge: 31_000_000}}
	for i, t := range tableSpecs {
		last := s.lastVacuumed[t.name]
		analyzed := last.Add(-3 * time.Minute)
		st.Tables = append(st.Tables, client.TableMaintenance{
			Schema: "public", Name: t.name, Live: t.live, Dead: s.deadTuples(t.name), LastAutovacuum: &last, LastAutoanalyze: &analyzed,
			XIDAge: int64(8_000_000*(i+1)) + int64(s.tick)*200, FreezeMaxAge: freezeMax,
		})
	}
	sort.SliceStable(st.Tables, func(i, j int) bool { return st.Tables[i].DeadRatio() > st.Tables[j].DeadRatio() })
	if h, ok := s.backends[PIDHolder]; ok {
		since := h.xactStart
		st.Holders = append(st.Holders, client.XminHolder{
			Kind: client.HolderSession, ID: itoa(h.pid), PID: h.pid, User: h.user, Detail: h.app + ", " + h.state,
			Query: h.query, Age: 900_000 + int64(s.now.Sub(h.xactStart).Seconds())*1_300, Since: &since,
		})
	}
	st.Holders = append(st.Holders, client.XminHolder{Kind: client.HolderSlotCatalog, ID: "analytics_cdc", Detail: "logical slot", Age: 9_400_000})
	return st, nil
}

// Explain returns a canned plan: the demo has no catalogs to plan against.
func (s *Sim) Explain(_ context.Context, req client.ExplainRequest) (*client.ExplainResult, error) {
	plan := "Aggregate  (cost=48211.31..48211.32 rows=1 width=8)\n  ->  Seq Scan on events  (cost=0.00..45711.25 rows=1000025 width=0)\n        Filter: (created_at > (now() - '30 days'::interval))"
	if strings.Contains(strings.ToLower(req.SQL), "accounts") {
		plan = "Index Scan using accounts_pkey on accounts  (cost=0.43..8.45 rows=1 width=96)\n  Index Cond: (id = 42)"
	}
	return &client.ExplainResult{
		Plan: plan, Statement: strings.TrimSuffix(strings.TrimSpace(req.SQL), ";"),
		Database: "appdb", Role: "demo", SearchPath: "public", ServerVersion: 160004,
	}, nil
}

// ExplainPrivileged is false: the simulated role runs no programs, so planning
// never asks for confirmation.
func (s *Sim) ExplainPrivileged(context.Context) (bool, error) { return false, nil }

// CancelQuery ends the backend's statement; a backend with none is unaffected.
func (s *Sim) CancelQueryByID(_ context.Context, t client.Target) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.target(t)
	if err != nil {
		return err
	}
	if b == nil || b.state != "active" {
		return nil
	}
	s.canceled++
	b.state, b.waitType, b.wait, b.blockedBy = "idle", "", "", 0
	b.until = time.Time{}
	b.xactStart = time.Time{}
	return nil
}

// TerminateBackend makes the backend disappear. Whatever waited on its locks
// moves on at the next step.
func (s *Sim) TerminateBackendByID(_ context.Context, t client.Target) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.target(t)
	if err != nil || b == nil {
		return err
	}
	pid := b.pid
	s.terminated++
	if b.scripted {
		s.retired[pid] = true
	}
	delete(s.backends, pid)
	return nil
}

// target finds the backend t names, nil when its PID is not running. Like the
// real signal path it refuses (client.ErrBackendGone) a PID that now belongs to
// another session, transaction or query than the one t pinned, and a session
// t's guard excludes. A zero time in t is not checked.
func (s *Sim) target(t client.Target) (*backend, error) {
	b, ok := s.backends[t.Backend.PID]
	if !ok {
		return nil, nil
	}
	same := func(want, have time.Time) bool { return want.IsZero() || want.Equal(have) }
	gone := !same(t.Backend.BackendStart, b.start)
	switch t.Scope {
	case client.ScopeTransaction:
		gone = gone || !same(t.Start, b.xactStart)
	case client.ScopeQuery:
		gone = gone || !same(t.Start, b.queryStart)
	}
	g := t.Guard
	gone = gone || (g.ClientBackendOnly && b.system) ||
		(g.NotSuperuser && b.user == "postgres") || (g.NotReplication && b.user == "replicator")
	if gone {
		return nil, client.ErrBackendGone
	}
	return b, nil
}

// ReadOnly: the demo acts on its simulation.
func (s *Sim) ReadOnly() bool { return false }

// OwnBackend: none of the simulated sessions is tusk's own.
func (s *Sim) OwnBackend(int) bool { return false }

// RoleAttributes reports the simulated roles, so the kill guards can tell a
// protected superuser or replication role from an ordinary one.
func (s *Sim) RoleAttributes(ctx context.Context) ([]client.RoleAttr, error) {
	roles, err := s.GetRoles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]client.RoleAttr, 0, len(roles))
	for _, r := range roles {
		out = append(out, client.RoleAttr{Name: r.Name, Superuser: r.IsSuperuser, Replication: r.Name == "replicator"})
	}
	return out, nil
}

// Capabilities reports a fully privileged role: the simulation hides nothing.
func (s *Sim) Capabilities(context.Context) (client.Capabilities, error) {
	return client.Capabilities{
		User: "demo", ReadAllStats: true, SignalBackend: true,
		StatStatements: client.StatStatementsOK, ServerVersionNum: 160004,
	}, nil
}

// Terminated and Canceled count the actions taken on the simulation.
func (s *Sim) Terminated() int { s.mu.Lock(); defer s.mu.Unlock(); return s.terminated }
func (s *Sim) Canceled() int   { s.mu.Lock(); defer s.mu.Unlock(); return s.canceled }
