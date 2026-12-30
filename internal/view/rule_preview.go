package view

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// This file is the live "would match N now" preview shown under the rule
// editor. It is split so the logic is testable without a terminal:
//
//   - SnapshotCache: the latest Snapshot the app already fetched (no extra
//     queries are made for the preview).
//   - ComputePreview / RenderPreview: pure functions.
//   - previewRunner: debounced, off-thread, latest-wins scheduling.
//   - rulePreviewPane: the tview glue.
//
// Nothing here can act on a backend: it only calls rules.CompileWhen and
// rules.PreviewContext.

// --- snapshot cache ---

// SnapshotCache holds the most recent rules.Snapshot fetched by the app's
// poller and notifies subscribers when a new one arrives. Safe for concurrent
// use; a nil *SnapshotCache behaves as an empty cache with no subscribers.
type SnapshotCache struct {
	mu   sync.RWMutex
	snap rules.Snapshot
	have bool
	subs map[int]func()
	next int
}

// NewSnapshotCache returns an empty cache.
func NewSnapshotCache() *SnapshotCache {
	return &SnapshotCache{subs: map[int]func(){}}
}

// Set stores snap as the latest snapshot and calls every subscriber (on the
// caller's goroutine, outside the cache's lock). The slices must not be
// mutated afterward.
func (c *SnapshotCache) Set(snap rules.Snapshot) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.snap, c.have = snap, true
	subs := make([]func(), 0, len(c.subs))
	for _, fn := range c.subs {
		subs = append(subs, fn)
	}
	c.mu.Unlock()
	for _, fn := range subs {
		fn()
	}
}

// Get returns the latest snapshot and whether one has been stored.
func (c *SnapshotCache) Get() (rules.Snapshot, bool) {
	if c == nil {
		return rules.Snapshot{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snap, c.have
}

// Subscribe registers fn to be called after each Set and returns a function
// that removes it.
func (c *SnapshotCache) Subscribe(fn func()) (unsubscribe func()) {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	id := c.next
	c.next++
	c.subs[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.subs, id)
		c.mu.Unlock()
	}
}

// HasSubscribers reports whether anything is waiting for snapshots. The app
// uses it to keep fetching snapshots while the editor is open even if no rules
// engine exists yet.
func (c *SnapshotCache) HasSubscribers() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.subs) > 0
}

// --- pure preview state ---

// PreviewKind says what a PreviewState represents.
type PreviewKind int

// Preview kinds.
const (
	PreviewIdle     PreviewKind = iota // no expression typed yet
	PreviewInvalid                     // the expression does not compile
	PreviewWaiting                     // compiles, but no snapshot has arrived yet
	PreviewOK                          // evaluated against a snapshot
	PreviewCanceled                    // superseded mid-evaluation; discard
)

// PreviewState is the outcome of previewing one (resource, expression) pair.
type PreviewState struct {
	Kind   PreviewKind
	Err    string // compile error, for PreviewInvalid
	Result rules.PreviewResult
}

// ComputePreview compiles expr for resource and, if it is valid and a snapshot
// is available, evaluates it with rules.PreviewContext. It is pure apart from
// honoring ctx; a canceled ctx yields PreviewCanceled.
func ComputePreview(ctx context.Context, resource, expr string, snap rules.Snapshot, haveSnap bool) PreviewState {
	if strings.TrimSpace(expr) == "" {
		return PreviewState{Kind: PreviewIdle}
	}
	rt := rules.ResourceType(resource)
	prg, err := rules.CompileWhen(rt, expr)
	if err != nil {
		return PreviewState{Kind: PreviewInvalid, Err: err.Error()}
	}
	if !haveSnap {
		return PreviewState{Kind: PreviewWaiting}
	}
	res, err := rules.PreviewContext(ctx, rules.Rule{Name: "(preview)", Resource: rt, Program: prg, Expression: expr}, snap)
	if err != nil {
		return PreviewState{Kind: PreviewCanceled}
	}
	return PreviewState{Kind: PreviewOK, Result: res}
}

// previewRows is how many matched rows RenderPreview lists.
const previewRows = 4

// RenderPreview formats a state as tview-colored text.
func RenderPreview(s PreviewState) string {
	const (
		dim = "[#808080]"
		red = "[#FF5F5F]"
		grn = "[#00D700]"
		cyn = "[#00D7FF]"
	)
	switch s.Kind {
	case PreviewIdle:
		return dim + "Type an expression to preview what it would match.[-]"
	case PreviewInvalid:
		lines := strings.Split(s.Err, "\n")
		if len(lines) > 3 {
			lines = lines[:3]
		}
		return red + "Cannot preview: " + tview.Escape(strings.Join(lines, "\n")) + "[-]"
	case PreviewWaiting:
		return dim + "Waiting for the first snapshot...[-]"
	case PreviewCanceled:
		return ""
	}

	r := s.Result
	var b strings.Builder
	color := grn
	if len(r.Matches) > 0 {
		color = cyn
	}
	fmt.Fprintf(&b, "%swould match %d of %d %s now[-]", color, len(r.Matches), r.Evaluated, previewResource(r.Resource))
	if r.ErrorCount > 0 {
		first := r.Errors[0]
		fmt.Fprintf(&b, "\n%s%d evaluation %s (counted as no match), e.g. pid %d: %s[-]",
			red, r.ErrorCount, pluralWord(r.ErrorCount, "error", "errors"), first.PID,
			tview.Escape(render.Truncate(firstLineOf(first.Message), 40)))
	}
	for i, m := range r.Matches {
		if i == previewRows {
			fmt.Fprintf(&b, "\n%s... and %d more[-]", dim, len(r.Matches)-previewRows)
			break
		}
		fmt.Fprintf(&b, "\n%-7d %-10s %-12s %7s  %s", m.PID, render.Truncate(dashIfEmpty(m.User), 10), render.Truncate(dashIfEmpty(m.App), 12),
			render.FormatDuration(m.Duration), tview.Escape(render.Truncate(m.Query, 24)))
	}
	return b.String()
}

func previewResource(rt rules.ResourceType) string {
	switch rt {
	case rules.ResourceQuery:
		return "queries"
	case rules.ResourceTransaction:
		return "transactions"
	case rules.ResourceLock:
		return "locks"
	}
	return string(rt)
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// --- debounced, latest-wins runner ---

// previewRunner schedules ComputePreview off the caller's goroutine. Submit is
// debounced; a newer Submit/Refresh cancels the in-flight evaluation and
// guarantees the older result is never delivered (latest wins). deliver is
// always called from a worker goroutine, never from the caller of Submit.
type previewRunner struct {
	debounce time.Duration
	// schedule runs f after d on its own goroutine and returns a stop func.
	schedule func(d time.Duration, f func()) (stop func() bool)
	snapshot func() (rules.Snapshot, bool)
	compute  func(ctx context.Context, resource, expr string, snap rules.Snapshot, have bool) PreviewState
	deliver  func(PreviewState)

	mu       sync.Mutex
	gen      uint64
	resource string
	expr     string
	have     bool // Submit has been called at least once
	stop     func() bool
	cancel   context.CancelFunc
	closed   bool
}

func realSchedule(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// Submit sets the (resource, expression) to preview and schedules an
// evaluation after the debounce interval, replacing any pending or running one.
func (r *previewRunner) Submit(resource, expr string) {
	r.mu.Lock()
	r.resource, r.expr, r.have = resource, expr, true
	r.arm(r.debounce)
	r.mu.Unlock()
}

// Refresh re-evaluates the last submitted expression immediately against the
// newest snapshot (called when a new snapshot arrives). It does nothing before
// the first Submit.
func (r *previewRunner) Refresh() {
	r.mu.Lock()
	if r.have {
		r.arm(0)
	}
	r.mu.Unlock()
}

// Close stops pending work; nothing is delivered afterward.
func (r *previewRunner) Close() {
	r.mu.Lock()
	r.closed = true
	r.gen++
	if r.stop != nil {
		r.stop()
		r.stop = nil
	}
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	r.mu.Unlock()
}

// arm supersedes pending/in-flight work and schedules a new run. r.mu held.
func (r *previewRunner) arm(delay time.Duration) {
	if r.closed {
		return
	}
	r.gen++
	if r.stop != nil {
		r.stop()
	}
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	gen := r.gen
	r.stop = r.schedule(delay, func() { r.run(gen) })
}

func (r *previewRunner) run(gen uint64) {
	r.mu.Lock()
	if r.closed || gen != r.gen {
		r.mu.Unlock()
		return
	}
	resource, expr := r.resource, r.expr
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.mu.Unlock()
	defer cancel()

	snap, have := r.snapshot()
	state := r.compute(ctx, resource, expr, snap, have)

	r.mu.Lock()
	stale := r.closed || gen != r.gen
	if !stale {
		r.cancel = nil
	}
	r.mu.Unlock()
	if stale || state.Kind == PreviewCanceled {
		return
	}
	r.deliver(state)
}

// --- tview pane ---

const (
	// previewDebounce is how long typing must pause before re-evaluating.
	previewDebounce = 150 * time.Millisecond
	// previewPaneHeight is the pane's height including its border.
	previewPaneHeight = 9
	// previewStaleAfter: a pane that has not been drawn for this long belongs
	// to a closed form (Esc removes the page without notifying the form).
	previewStaleAfter = 10 * time.Second
)

type rulePreviewPane struct {
	view     *tview.TextView
	runner   *previewRunner
	unsub    func()
	lastDraw atomic.Int64 // unix nanos of the last draw
	now      func() time.Time
}

// newRulePreviewPane builds the pane. Results are applied with
// app.QueueUpdateDraw from the runner's worker goroutine (never the UI
// goroutine). With a nil app (tests) they are applied directly.
func newRulePreviewPane(app UI, cache *SnapshotCache) *rulePreviewPane {
	p := &rulePreviewPane{now: time.Now}
	p.lastDraw.Store(p.now().UnixNano())

	p.view = tview.NewTextView().SetDynamicColors(true).SetWrap(true)
	p.view.SetBackgroundColor(tcell.ColorDefault)
	p.view.SetBorder(true).SetBorderColor(theme.ColorBorder).
		SetTitle(" Live preview ").SetTitleColor(theme.ColorLogo)
	p.view.SetText(RenderPreview(PreviewState{Kind: PreviewIdle}))
	p.view.SetDrawFunc(func(_ tcell.Screen, x, y, w, h int) (int, int, int, int) {
		p.lastDraw.Store(p.now().UnixNano())
		// Return the inner rect: one cell in for the border.
		return x + 1, y + 1, max(w-2, 0), max(h-2, 0)
	})

	apply := func(text string) {
		if app == nil {
			p.view.SetText(text)
			return
		}
		app.QueueUpdateDraw(func() { p.view.SetText(text) })
	}
	p.runner = &previewRunner{
		debounce: previewDebounce,
		schedule: realSchedule,
		snapshot: cache.Get,
		compute:  ComputePreview,
		deliver:  func(s PreviewState) { apply(RenderPreview(s)) },
	}
	p.unsub = cache.Subscribe(p.onSnapshot)
	return p
}

// onSnapshot runs on the poller goroutine when a new snapshot is cached.
func (p *rulePreviewPane) onSnapshot() {
	if p.now().Sub(time.Unix(0, p.lastDraw.Load())) > previewStaleAfter {
		p.Close()
		return
	}
	p.runner.Refresh()
}

// Primitive returns the pane's widget.
func (p *rulePreviewPane) Primitive() tview.Primitive { return p.view }

// Update re-previews for the expression currently being edited. Safe to call
// from the UI goroutine: it only schedules work.
func (p *rulePreviewPane) Update(resource, expr string) {
	if p == nil {
		return
	}
	p.runner.Submit(resource, expr)
}

// Close detaches the pane from the snapshot feed and stops pending work.
func (p *rulePreviewPane) Close() {
	if p == nil {
		return
	}
	p.unsub()
	p.runner.Close()
}

// RuleFormOption customizes NewRuleForm.
type RuleFormOption func(*ruleFormOptions)

type ruleFormOptions struct {
	snaps *SnapshotCache
}

// WithSnapshots enables the live match preview, fed by the app's latest
// snapshot cache.
func WithSnapshots(c *SnapshotCache) RuleFormOption {
	return func(o *ruleFormOptions) { o.snaps = c }
}
