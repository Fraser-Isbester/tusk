# Agents

## Project

Tusk is a k9s-style terminal UI for PostgreSQL monitoring, written in Go. It connects to live Postgres instances and provides real-time views of queries, transactions, sessions, locks, tables, indexes, slow statements (`pg_stat_statements`), databases, and roles. It includes a CEL-based rules engine for policy enforcement with a copilot-style manual action system.

## Architecture

```
cmd/tusk/main.go          Entry point, CLI flags, profile resolution, engine setup
internal/config/           YAML config with profiles, connection strings, rule definitions
internal/db/               PostgreSQL connectivity (pgx pool), query methods, data types
internal/snapshot/         Shared poller: one pg_stat_activity fetch per tick, fanned out to views and rules
internal/blocking/         Pure builder: lock pairs -> blocking forest (roots, aggregates, cycles); no UI
internal/rules/            CEL rules engine, violation store, action executors
internal/notify/           Webhook/Slack notifications for tuskd (queues, retries, dedupe)
internal/tui/              TUI application (tview), views, detail panes, navigation
internal/tui/theme/        Color palette and styles
internal/tui/views/        Individual view implementations (queries, transactions, etc.)
internal/tui/refresh/      Shared pause/interval source (Refresher) and the pausable snapshot Display
internal/health/           Fetch health Tracker (Report/Status) and error Classify; drives the status-bar indicator and view stale marks
scripts/                   Load testing and seed data
```

## Key types

- `db.ResourceBase` — shared fields for all pg_stat_activity resources (PID, User, App, Database, State, BackendStart)
- `db.BackendID` — `(PID, BackendStart)` identity of one backend process; `Key()` gives the comparable form for map keys. Postgres reuses PIDs, so never key or act on bare PID
- `db.Query` — active query with duration, wait events, SQLcommenter tags, BlockedBy, QueryID, QueryStart
- `db.Transaction` — active transaction with XactStart, XactDuration, QueryDuration, LockCount
- `snapshot.Snapshot` — one tick's queries, transactions and locks plus per-resource errors (a failed resource has a nil slice and a non-nil error; never treat it as empty). `rules.Snapshot` is an alias
- `snapshot.Poller` — the single owner of activity polling: `Subscribe()` (latest-wins, buffered 1), `Latest()`, `Refresh()`, `SetPaused()`, `SetInterval()`; `Run` closes subscriber channels on exit; each resource fetch has its own timeout (`WithFetchTimeout`, default 5s)
- `snapshot.Feed` / `snapshot.Hub` — the `Subscribe/Latest/Refresh` interface views consume, and the latest-wins fan-out the Poller and Display share
- `refresh.Refresher` — owns pause state, the base interval and one-shot refresh; `refresh.Display` is a `Feed` that relays the Poller but freezes while paused; `refresh/refreshtest` gives specs hand-fired timers (no sleeps)
- `blocking.Node` / `blocking.BuildForest(locks, queries, txns)` — blocking forest: roots are unblocked blockers; `Blocked`/`LongestWait` follow the whole graph; `Duplicate` (multi-blocker repeat or cycle closer) nodes have no children; `Key()` is the session identity `(PID, BackendStart)`
- `rules.Violation` — rule violation, identified by `Target` (`db.Target`: backend plus xact_start for transaction rules, query_start for query rules; the blocked backend for lock rules), with timestamped event log (detected → action → cooldown → closed)
- `rules.Engine` — evaluates CEL rules against snapshots every 2s, manages violation store

## Conventions

- Views implement the `tui.View` interface: `Table()`, `Start()`, `Stop()`, `ItemCount()`, `SetFilter()`
- Detail views return `*tview.Flex` with split panes (Info, Query/Queries, Activity)
- Navigation uses a view stack with Esc to go back; `Navigator` callback for drill-down
- Tab/Shift-Tab cycles focus between panes in detail views
- All table views save/restore selection across refresh cycles
- `Stop()` methods guard against double-close with `v.done = nil` after close
- Views and detail views never fetch queries/transactions/locks themselves: subscribe to the `snapshot.Poller` in `Start()` (unsubscribe in `Stop()`), or read `Latest()`. Snapshot slices are shared, so copy before sorting or mutating. Call `poller.Refresh()` after a cancel/terminate
- Detail views return a `*views.DetailView`; `App.showDetail` records its `Stop`, which runs on Esc, page replacement, and when jumping to another top-level view
- Query history recording (`App`) and rules evaluation (`App`, `tuskd`) happen once per snapshot, not in views
- Views never build their own `time.Ticker`: polling views take a `refresh.Clock` (`clock.NewTicker(floor)`; floor 0 = every refresh interval, slow views pass their own cadence) and snapshot views read a `snapshot.Feed` (the app passes the `refresh.Display`, not the raw Poller). Pause, `r` refresh and `refresh_interval` all flow through the one `refresh.Refresher` the App owns
- Pause freezes the display only. The rules engine and query history subscribe to the raw `snapshot.Poller` and keep running while paused; do not route enforcement through the Display
- Fetch errors are never swallowed: every periodic fetcher reports to a `health.Reporter` (`Report(source, err)`; the `snapshot.Poller` via `WithHealth`, polling views via `SetHealth`) and bounds its fetch with `fetchWithTimeout`. A view keeps its last good rows on failure and shows them stale through its embedded `fetchStatus` (`succeeded`/`failed` after each fetch, `decorate`/`placeholder` in `render`). `health.Classify` words errors from pgconn types and SQLSTATE codes, never message text; only unknown errors show raw text (redacted, truncated). New fetchers and views must follow this
- The `slow`, `databases` and `roles` views (`:slow`/`:statements`, `:db`, `:roles`) select by row identity, not row number (`reselect`), and their `Selected*` accessors index the rows shown after the filter, not the raw list. `db.GetSlowQueries` returns `*db.ExtensionError` when `pg_stat_statements` is missing or not preloaded; the view then renders enable instructions and reports that to the health tracker as healthy (the server answered). `Enter` on a statement opens `NewSlowQueryDetailView` (`slow-detail`); on a database or role it switches to `queries` with that name as the filter. `:` matching prefers an exact name or alias over a prefix, so `r` and `s` stay aliases of rules and sessions
- Global single-letter keys must not fire while a text input has focus (`App.textInputFocused`)
- Query identity: `(PID, BackendStart)` for sessions, `(PID, XactStart)` for transactions
- Rule actions and the detail views' cancel/terminate keys take a `db.Target` (backend identity, plus the transaction or query it was about) and signal through `CancelQueryByID` / `TerminateBackendByID`, which verify it in the same SQL statement and return `db.ErrBackendGone` (recorded as an `action skipped` event) or `db.ErrIdentityUnknown` (start times hidden from the role) instead of signaling. Only the list views (queries, transactions, locks) still call the bare-PID `CancelQuery` / `TerminateBackend`
- SQL formatting is display-only via `formatSQL()` before `highlightSQL()`

## Blocking view

`:blocking` (aliases `tree`, `blockers`) is its own registered view (`views.Blocking`), not a mode of Locks, because its rows, selection identity and drill-down differ and Locks keeps its terminate key. Locks are authoritative for edges (every blocker `pg_blocking_pids` reports); queries and transactions only enrich identity. Selection is restored by session identity (exact occurrence first, then the session, then the row position). The view has no cancel/terminate keys by design; Enter opens lock detail (waiter) or transaction/query detail (root) through `SetOnSelect`. `queryLocks` uses a LEFT JOIN on the blocker so PID 0 (prepared transaction) is kept.

## Rules engine

Cancel/terminate pass guards first (`internal/rules/safety.go`): only `client backend`, protected roles/apps, and per-tick/per-minute caps; configured by profile `protect:` and `max_actions_per_*`. `NewEngine` takes functional options (`WithSafety`, `WithDirectory`, `WithClock`, `WithRetention`).

Rules are defined in YAML config per-profile using CEL expressions. The engine evaluates them every 2s against a snapshot of queries, transactions, and locks. Violations are recorded with an append-only event log. Actions (terminate, cancel, log) can be automatic or manually triggered from the Activity pane.

CEL environments are typed per resource (`QueryEnv`, `TransactionEnv`, `LockEnv`) with fields mapped from the Go structs to `map[string]any` activations.

## Build and test

```bash
task build          # go build -o tusk ./cmd/tusk
task run            # build + run with dev profile
task db:up          # start local Postgres in Docker
task loadtest       # generate realistic load
task test           # run all tests with Ginkgo
task test:integration # include specs against a real Postgres (TUSK_TEST_DSN)
task check          # run vet + fmt check + tests
./tusk -P <profile> # run with a named profile
./tusk '<dsn>'      # run with a direct connection string
```

## Dependencies

- `rivo/tview` + `gdamore/tcell` — TUI framework
- `jackc/pgx/v5` — PostgreSQL driver and connection pool
- `google/cel-go` — Common Expression Language for rule evaluation
- `spf13/cobra` — CLI framework
- `gopkg.in/yaml.v3` — config parsing
