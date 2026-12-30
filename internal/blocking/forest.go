// Package blocking turns the flat blocked/blocking pairs of a snapshot into a
// forest: roots are sessions that block others without being blocked
// themselves, children are the sessions they block. It is pure (no UI, no
// database) so every shape a real server can produce is testable.
package blocking

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
)

// Node is one occurrence of a session in the forest.
type Node struct {
	PID          int
	BackendStart time.Time // zero when the session is not in the queries snapshot
	User, App    string
	State        string // pg_stat_activity state; "" when unknown
	Query        string // current or last statement

	// Prepared marks the PID 0 pseudo-session Postgres reports for a prepared
	// transaction: it holds locks but has no backend. All prepared
	// transactions share this one node because the server does not say which.
	Prepared bool
	// Missing marks a session absent from the queries snapshot (a race
	// between fetches, or a prepared transaction); identity comes from the
	// lock rows.
	Missing bool

	// What this occurrence waits for, from the lock row linking it to its
	// parent. Zero for roots.
	LockType, Mode, Relation string
	Wait                     time.Duration

	// Link is the lock row joining this occurrence to its parent; nil for roots.
	Link *client.Lock

	// TxnAge is how long the session's transaction has been open (0 if the
	// transactions snapshot does not have it).
	TxnAge time.Duration

	// Blocked is the number of distinct sessions transitively blocked by this
	// one; LongestWait the longest wait among them. Both follow the whole
	// blocking graph, not just the subtree shown under this occurrence.
	Blocked     int
	LongestWait time.Duration

	// Duplicate marks a repeat of a session already shown earlier in the
	// forest (blocked by several blockers, or the closing edge of a cycle).
	// Duplicates have no children; the first occurrence carries the subtree.
	Duplicate bool
	// Cycle marks a session on a blocking cycle, a deadlock in progress or an
	// inconsistent snapshot. The cycle is broken at the session shown twice.
	Cycle bool

	Children []*Node
}

// IdleInTransaction reports whether the session holds its locks while doing
// nothing, the usual culprit behind a pile-up.
func (n *Node) IdleInTransaction() bool {
	return strings.HasPrefix(n.State, "idle in transaction")
}

// Key identifies the session across refreshes: PID plus backend start when
// known, so a reused PID is a different session.
func (n *Node) Key() string {
	if n.BackendStart.IsZero() {
		return fmt.Sprintf("%d", n.PID)
	}
	return fmt.Sprintf("%d@%d", n.PID, n.BackendStart.UnixNano())
}

type session struct {
	pid     int
	node    Node // identity fields only
	waits   []client.Lock
	blocks  []int // pids this session blocks, sorted
	blocked int   // distinct sessions transitively blocked
	longest time.Duration
	cycle   bool
	placed  bool
}

// BuildForest builds the blocking forest. locks is authoritative for who
// blocks whom (every blocker pg_blocking_pids reported, not just the first);
// queries and txns only add identity and transaction age. Output is
// deterministic: siblings are ordered by transitive blocked count, then
// longest wait, then PID.
func BuildForest(locks []client.Lock, queries []client.Query, txns []client.Transaction) []*Node {
	if len(locks) == 0 {
		return nil
	}
	qByPID := make(map[int]client.Query, len(queries))
	for _, q := range queries {
		qByPID[q.PID] = q
	}
	tByPID := make(map[int]client.Transaction, len(txns))
	for _, t := range txns {
		tByPID[t.PID] = t
	}

	sessions := map[int]*session{}
	get := func(pid int) *session {
		s := sessions[pid]
		if s == nil {
			s = &session{pid: pid}
			sessions[pid] = s
		}
		return s
	}
	type edge struct{ blocker, blocked int }
	seen := map[edge]bool{}
	blockerCount := map[int]int{}
	for _, l := range locks {
		if l.BlockedPID == l.BlockingPID {
			continue
		}
		e := edge{l.BlockingPID, l.BlockedPID}
		if seen[e] {
			continue
		}
		seen[e] = true
		blocked, blocker := get(l.BlockedPID), get(l.BlockingPID)
		blocked.waits = append(blocked.waits, l)
		blocker.blocks = append(blocker.blocks, l.BlockedPID)
		blockerCount[l.BlockedPID]++
		if blocked.node.User == "" {
			blocked.node.User, blocked.node.App, blocked.node.Query = l.BlockedUser, l.BlockedApp, l.BlockedQuery
		}
		if blocker.node.User == "" {
			blocker.node.User, blocker.node.App, blocker.node.Query = l.BlockingUser, l.BlockingApp, l.BlockingQuery
		}
	}
	for pid, s := range sessions {
		s.node.PID = pid
		s.node.Prepared = pid == 0
		if q, ok := qByPID[pid]; ok {
			s.node.BackendStart = q.BackendStart
			s.node.User, s.node.App, s.node.State, s.node.Query = q.User, q.App, q.State, q.QueryText
		} else {
			s.node.Missing = true
		}
		if t, ok := tByPID[pid]; ok {
			s.node.TxnAge = t.XactDuration
			if s.node.Missing {
				s.node.User, s.node.App, s.node.State, s.node.BackendStart = t.User, t.App, t.State, t.BackendStart
				if t.QueryText != "" {
					s.node.Query = t.QueryText
				}
			}
		}
		sort.Ints(s.blocks)
	}

	// A session's own wait is its longest lock wait; aggregates follow
	// reachability so a cycle or shared waiter is counted once.
	ownWait := func(s *session) time.Duration {
		var w time.Duration
		for _, l := range s.waits {
			w = max(w, l.WaitDuration)
		}
		return w
	}
	for _, s := range sessions {
		visited := map[int]bool{s.pid: true}
		stack := append([]int(nil), s.blocks...)
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if visited[pid] {
				continue
			}
			visited[pid] = true
			s.blocked++
			t := sessions[pid]
			s.longest = max(s.longest, ownWait(t))
			stack = append(stack, t.blocks...)
		}
	}

	byWeight := func(pids []int) []int {
		out := append([]int(nil), pids...)
		sort.SliceStable(out, func(i, j int) bool {
			a, b := sessions[out[i]], sessions[out[j]]
			if a.blocked != b.blocked {
				return a.blocked > b.blocked
			}
			if a.longest != b.longest {
				return a.longest > b.longest
			}
			return a.pid < b.pid
		})
		return out
	}

	onPath := map[int]bool{}
	var build func(s *session, via *client.Lock) *Node
	build = func(s *session, via *client.Lock) *Node {
		n := s.node
		n.Blocked, n.LongestWait = s.blocked, s.longest
		if via != nil {
			n.Link = via
			n.LockType, n.Mode, n.Relation, n.Wait = via.LockType, via.Mode, via.Relation, via.WaitDuration
		}
		switch {
		case onPath[s.pid]:
			// Back edge: the blockers form a cycle. Show the repeat as a leaf.
			n.Duplicate, n.Cycle = true, true
			s.cycle = true
			return &n
		case s.placed:
			n.Duplicate = true
			return &n
		}
		s.placed = true
		onPath[s.pid] = true
		for _, pid := range byWeight(s.blocks) {
			child := sessions[pid]
			var link *client.Lock
			for i := range child.waits {
				if child.waits[i].BlockingPID == s.pid {
					link = &child.waits[i]
					break
				}
			}
			n.Children = append(n.Children, build(child, link))
		}
		delete(onPath, s.pid)
		return &n
	}

	var roots, rest []int
	for pid := range sessions {
		if blockerCount[pid] == 0 {
			roots = append(roots, pid)
		} else {
			rest = append(rest, pid)
		}
	}
	var forest []*Node
	for _, pid := range byWeight(roots) {
		forest = append(forest, build(sessions[pid], nil))
	}
	// Sessions no root reaches sit on a cycle with no outside blocker (a
	// deadlock in progress). Break it deterministically at the heaviest,
	// lowest-PID unplaced session.
	for {
		var left []int
		for _, pid := range rest {
			if !sessions[pid].placed {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			break
		}
		forest = append(forest, build(sessions[byWeight(left)[0]], nil))
	}
	// Flag the first occurrence of each session whose repeat closed a cycle,
	// so both ends of the back edge are visible.
	Walk(forest, func(n *Node, _ int) {
		if sessions[n.PID].cycle {
			n.Cycle = true
		}
	})
	return forest
}

// Walk calls fn for every node in display order (parents before children),
// with its depth (0 for roots).
func Walk(forest []*Node, fn func(n *Node, depth int)) {
	var walk func(n *Node, d int)
	walk = func(n *Node, d int) {
		fn(n, d)
		for _, c := range n.Children {
			walk(c, d+1)
		}
	}
	for _, r := range forest {
		walk(r, 0)
	}
}

// WaitingSessions is the number of distinct sessions waiting on a lock.
func WaitingSessions(locks []client.Lock) int {
	seen := map[int]bool{}
	for _, l := range locks {
		seen[l.BlockedPID] = true
	}
	return len(seen)
}
