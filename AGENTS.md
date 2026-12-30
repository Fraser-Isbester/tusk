# Agents

## Project

Tusk is a k9s-style terminal UI for PostgreSQL monitoring, written in Go. It connects to live Postgres instances and provides real-time views of queries, transactions, sessions, locks, tables, indexes, slow statements (`pg_stat_statements`), databases, roles, and replication. It includes a CEL-based rules engine for policy enforcement with a copilot-style manual action system.

## Architecture

```
cmd/tusk/main.go          Entry point, CLI flags, profile resolution, engine setup
internal/config/           YAML config with profiles, connection strings, rule definitions
internal/view/             The App, one view per resource, detail panes, navigation; `Browser[T]` is the generic list view and `registrar.go` the table of views
internal/view/cmd/         Colon-command registry and parser (`:queries`, aliases, `:profile`, `:db`)
internal/ui/               Widgets that know nothing about Postgres: `ui.Table` paints `model1.TableData` and restores the cursor; fetch-status decoration; `ui/splash`
internal/model/            `model.Table[T]`: the rows of one resource, their fetch status and the loop that refreshes them
internal/render/           One `Renderer[T]` per resource (resource -> `model1.Row`), plus shared formatting (`FormatDuration`, `EscapeTags`, `Level`, ...)
internal/dao/              One accessor per resource: `Lister[T]` asks the server, `Folder[T]` reads the activity snapshots, `Getter[T]` reads one status object
internal/model1/           Table data passed between the layers (`Header`, `Row`, `Note`, `Status`, `TableData`) and the row `Filter`
internal/watch/            Shared poller (one pg_stat_activity fetch per tick, fanned out to views and rules), the pause/interval source (Refresher) and the pausable snapshot Display
internal/client/           PostgreSQL connectivity (pgx pool), query methods, data types; `client.Source` is the interface everything reads through (`clienttest.Fake` in specs)
internal/session/          Session: pool + tunnel + poller + rules engine + history + health, one constructor (Opener.Open / New), ordered Close
internal/demo/             Deterministic simulated server for `tusk --demo` / `tusk demo`: implements `client.Source` in memory on a virtual clock, plus the demo session and its dry-run rules
internal/blocking/         Pure builder: lock pairs -> blocking forest (roots, aggregates, cycles); no UI
internal/rules/            CEL rules engine, violation store, action executors
internal/notify/           Webhook/Slack notifications for tuskd (queues, retries, dedupe)
internal/theme/            Color palette and styles
internal/workspace/        Pure workspace state (active view, drawer layout) and its reducer; no UI
internal/health/           Fetch health Tracker (Report/Status) and error Classify; drives the status-bar indicator and view stale marks
internal/sqlscan/          Lexical SQL scanner: statement boundaries, $n placeholders, clean ends; no deps
internal/clipboard/        Clipboard interface, OSC 52 encoder, native tools, mode selection; no UI deps
scripts/                   Load testing and seed data
```

### Layers

The TUI follows scry's layering. From the top: `view` -> `ui` -> `model` -> `render` -> `dao` -> `model1` -> `watch` -> `client`. Dependencies point down that list, never up (`internal/view/layers_test.go` checks it). One resource is one file with the same stem in each layer (`dao/locks.go`, `render/locks.go`, `view/locks.go`).

A list view is a `view.Browser[T]` plus what is its own:

- `dao`: where the rows come from. Polled resources wrap a `client.Source` method in a `Lister[T]`; queries, transactions and locks are `Folder[T]`s over the shared snapshots and own what is kept between them (the completed history); rules and violations list the engine's in-memory state.
- `render`: what a row says. `Render(o, row)` sets the cells and colors, `row.ID` (the identity the cursor follows) and `row.Match` (what the filter is tested against, when that is not the cells). A renderer is built fresh for each paint and holds whatever a row needs beyond the resource (this tick's violations, the user filter). `HistoryRenderer` adds the grey ended rows, `Sorter` the Shift+letter orders.
- `model.Table[T]`: `NewPolled` (lists on a `watch.Clock` ticker, reports to the health tracker), `NewFed` (folds each snapshot of a `watch.Feed`) or `NewLive` (repaints every tick and lists as it paints). It keeps the last good rows on a failed fetch and says so in `model1.Status`. `Peek` renders, filters and sorts for one paint.
- `ui.Table`: paints the header, notes and rows, draws the STALE/ERROR border from the status, and puts the cursor back by the view's `ui.Restore` policy.
- `view`: the wrapper embeds `*Browser[T]` and adds keys, typed `Selected*` accessors and setters; `registrar.go` says how it is built for an App and what Enter does.

To add a list view: write the three files, add a `viewer` entry in `internal/view/registrar.go`, a command in `internal/view/cmd`, and the name in the App's view order. Blocking (a tree), replication and maintenance (pane stacks) are custom views; they still read through a dao and format through render.

## Key types

- `client.ResourceBase` — shared fields for all pg_stat_activity resources (PID, User, App, Database, State, BackendStart)
- `client.BackendID` — `(PID, BackendStart)` identity of one backend process; `Key()` gives the comparable form for map keys. Postgres reuses PIDs, so never key or act on bare PID
- `client.Query` — active query with duration, wait events, SQLcommenter tags, BlockedBy, QueryID, QueryStart
- `client.Transaction` — active transaction with XactStart, XactDuration, QueryDuration, LockCount
- `watch.Snapshot` — one tick's queries, transactions and locks plus per-resource errors (a failed resource has a nil slice and a non-nil error; never treat it as empty). `rules.Snapshot` is an alias
- `watch.Poller` — the single owner of activity polling: `Subscribe()` (latest-wins, buffered 1), `Latest()`, `Refresh()`, `SetPaused()`, `SetInterval()`; `Run` closes subscriber channels on exit; each resource fetch has its own timeout (`WithFetchTimeout`, default 5s)
- `watch.Feed` / `watch.Hub` — the `Subscribe/Latest/Refresh` interface views consume, and the latest-wins fan-out the Poller and Display share
- `watch.Refresher` — owns pause state, the base interval and one-shot refresh; `watch.Display` is a `Feed` that relays the Poller but freezes while paused; `watch/watchtest` gives specs hand-fired timers (no sleeps)
- `blocking.Node` / `blocking.BuildForest(locks, queries, txns)` — blocking forest: roots are unblocked blockers; `Blocked`/`LongestWait` follow the whole graph; `Duplicate` (multi-blocker repeat or cycle closer) nodes have no children; `Key()` is the session identity `(PID, BackendStart)`
- `rules.Violation` — rule violation, identified by `Target` (`client.Target`: backend plus xact_start for transaction rules, query_start for query rules; the blocked backend for lock rules), with timestamped event log (detected → action → cooldown → closed)
- `rules.Engine` — evaluates CEL rules against snapshots every 2s, manages violation store

## Conventions

- Views implement the `view.View` interface: `Table()`, `Start()`, `Stop()`, `ItemCount()`, `SetFilter()`. List views get all five from the embedded `view.Browser[T]`
- Detail views return `*tview.Flex` with split panes (Info, Query/Queries, Activity)
- Navigation uses a view stack with Esc to go back; `Navigator` callback for drill-down
- Tab/Shift-Tab cycles focus between panes in detail views
- All table views save/restore selection across refresh cycles. A browser picks a `ui.Restore` policy: `RestoreKeyOrClamp` where keys signal the selected session (queries, transactions, locks), `RestoreKey` (slow, databases, roles), `RestoreIndex`, or `RestoreIndexOrFirst` (rules)
- `Stop()` methods guard against double-close with `done = nil` after close (`model.Table.Stop` for browsers) and never wait
- Views and detail views never fetch queries/transactions/locks themselves: subscribe to the `watch.Poller` in `Start()` (unsubscribe in `Stop()`), or read `Latest()`. Snapshot slices are shared, so copy before sorting or mutating. Call `poller.Refresh()` after a cancel/terminate
- Detail views return a `*view.DetailView`; `App.showDetail` records its `Stop`, which runs on Esc, page replacement, and when jumping to another top-level view
- Query history recording (`App`) and rules evaluation (`App`, `tuskd`) happen once per snapshot, not in views
- Views never build their own `time.Ticker`: polling views take a `watch.Clock` (`clock.NewTicker(floor)`; floor 0 = every refresh interval, slow views pass their own cadence) and snapshot views read a `watch.Feed` (the app passes the `watch.Display`, not the raw Poller). For a browser the `model.Table` owns that loop. Pause, `r` refresh and `refresh_interval` all flow through the one `watch.Refresher` the App owns
- Pause freezes the display only. The rules engine and query history subscribe to the raw `watch.Poller` and keep running while paused; do not route enforcement through the Display
- Fetch errors are never swallowed: every periodic fetcher reports to a `health.Reporter` (`Report(source, err)`; the `watch.Poller` via `WithHealth`, polling views via `SetHealth`) and bounds its fetch with a timeout. A view keeps its last good rows on failure and shows them stale: `model.Table` does all of this for a browser (`model1.Status`, drawn by `ui.Decorate` and `ui.Placeholder`), and the custom views (blocking, replication, maintenance) embed a `fetchStatus` (`succeeded`/`failed` after each fetch, `decorate`/`placeholder` when they paint); the two that fetch for themselves bound the fetch with `fetchWithTimeout`. `health.Classify` words errors from pgconn types and SQLSTATE codes, never message text; only unknown errors show raw text (redacted, truncated). New fetchers and views must follow this
- The `slow`, `databases` and `roles` views (`:slow`/`:statements`, `:db`, `:roles`) select by row identity, not row number (`ui.RestoreKey`). Every browser's `Selected*` accessor returns the row as drawn after the filter, not an index into the raw list. `client.GetSlowQueries` returns `*client.ExtensionError` when `pg_stat_statements` is missing or not preloaded; the view then renders enable instructions and reports that to the health tracker as healthy (the server answered). `Enter` on a statement opens `NewSlowQueryDetailView` (`slow-detail`); on a database or role it switches to `queries` with that name as the filter. `:` matching prefers an exact name or alias over a prefix, so `r` and `s` stay aliases of rules and sessions
- Global single-letter keys must not fire while a text input has focus (`App.textInputFocused`)
- Query identity: `(PID, BackendStart)` for sessions, `(PID, XactStart)` for transactions
- Rule actions and the detail views' cancel/terminate keys take a `client.Target` (backend identity, plus the transaction or query it was about) and signal through `CancelQueryByID` / `TerminateBackendByID`, which verify it in the same SQL statement and return `client.ErrBackendGone` (recorded as an `action skipped` event) or `client.ErrIdentityUnknown` (start times hidden from the role) instead of signaling. Only the list views (queries, transactions, locks) still call the bare-PID `CancelQuery` / `TerminateBackend`
- SQL formatting is display-only via `formatSQL()` before `highlightSQL()`

## Sessions and switching (`:profile`, `:db`)

A `session.Session` is the unit that is swapped: the `client.Source`, tunnel closer, `watch.Poller`, rules engine, query history and `health.Tracker`, built by one constructor. `cmd/tusk`, the setup screen and `:profile`/`:db` all go through `session.Opener.Open` (a `Dial` seam replaces `connect.Open` in specs); `session.New(Parts)` builds one around any source. `Close` is ordered and idempotent: poller and engine loop stop and are waited for, then `CloseDB`, then `CloseTunnel`. `Open` rejects an invalid profile (`InvalidProfileError`: interval, clipboard, rules) before dialing; startup exits on it instead of offering setup.

The App holds exactly one session and replaces it whole (`switch.go`): `beginSwitch` connects in a goroutine behind the `connecting-detail` modal (Esc cancels, the ctx stops a tunnel still coming up), `finishSwitch` runs on the UI goroutine, `swap` stops every view, removes every page, calls `bind(newSession)` and starts the new session's `sessionRuntime`; the old session is closed in a background goroutine (`closeInBackground`, tracked by `closeWG`) after its tracked fetches finish. Rules for contributors:

- `App.bind` is the only place session-derived fields (`a.db`, `a.engine`, `a.poller`, `a.health`, `a.refresher`, `a.display`, `a.queryHistory`, profile/color/readonly) are assigned, and it rebuilds every view. Never capture `a.db`/`a.display`/`a.engine` in a long-lived closure or goroutine outside `bind`/`startRuntime`; take what you need as arguments (see `fetchServerInfo`, which drops its result when the `gen` counter moved on).
- The UI goroutine must never wait on a goroutine that can block in `QueueUpdateDraw`. `sessionRuntime` tracks only goroutines that touch the source; the status clock and the header redraw are not waited for.
- The profile's engine is rebuilt on both `:profile` and `:db` (rules are bound to the profile, they follow it to the new database). Never move an engine, violation store, pending action or dialog between sessions.
- `:db`/`:database` and `:profile`/`:ctx` are matched exactly in `cmd.Registry.Parse`; the databases view is `:databases`/`:dbs`.
- Every goroutine other than the event loop reaches it through `App.ui` (a `poster`, which is a `view.UI`), never `a.app.QueueUpdate*` directly; views take a `view.UI`, not a `*tview.Application`. tview's `QueueUpdate` blocks until the loop runs the function, so a call that is still waiting when the loop ends never returns. Quit through `App.requestQuit` (never `a.app.Stop()` from a key handler or a spec): it closes the poster (later hand-offs become no-ops), waits off the UI goroutine for those in flight while the loop still runs, and only then stops the loop.
- Profile display uses `config.Profile.Endpoint()`, never the raw URL or DSN.

## Copying (`y` / `Y`)

`y` and `Y` are global keys handled in `App.setupKeys` (inert while a text input has focus). `App.copyPayload` asks the active list view, or the front detail page, for a `view.CopyPayload` through the `view.Copyable` interface (`CopyPayload(record bool)`): `Queries`, `Transactions`, `SlowQueries` and `*view.DetailView` implement it (`DetailView.copy` is set by the query, transaction, slow-query and lock detail constructors); every other list falls back to `view.TableRow` (selected row, headers as keys, tags stripped). `y` is the verbatim SQL, `Y` the `Key: value` record with `health.Redact` applied. A new view with a better payload implements `Copyable`; do not format the SQL (`formatSQL`/`highlightSQL` are display-only).

- The mechanism is a `clipboard.Clipboard` (`Copy(string) error`) from `clipboard.Select(mode, env, writer)`. Modes: `auto` (OSC 52, plus a native tool when not over SSH and a display is evident), `osc52`, `native`, `off`; config key `clipboard` at the top level or per profile (`config.ResolveClipboard`, validated in `validateTopLevel` at load and in `validateProfile` when a profile is resolved). Everything environmental (`GOOS`, env, `LookPath`, process execution, the terminal writer) is injected through `clipboard.Env`.
- `Copy` blocks, so `App.copyText` runs it in a goroutine and reports through `App.post` (`QueueUpdateDraw`). The OSC 52 writer is `App.writeTerminal`: it `QueueUpdate`s the write to `/dev/tty` onto the event loop, the goroutine that tcell draws on, so the sequence never interleaves with a frame. It is deliberately not `tcell.Screen.SetClipboard`, which silently does nothing unless tcell's terminfo entry for `$TERM` is XTermLike (false for `screen`, `linux`, most tmux setups). Never write to stdout or the tty from another goroutine.
- Every `Clipboard` sanitizes its text (`clipboard.Sanitize`: ESC, BEL, C0/C1 controls, CR, bidi overrides). OSC 52 payloads over `MaxOSC52Base64` are cut on a rune boundary with a visible notice and `Copy` returns `*clipboard.TruncatedError` (the copy happened; show a warning).
- Status messages go through `App.flashStatus`: they replace the key hints for 4s and the status clock repaints the hints once (`flashExpired`). Specs inject `App.now`, `App.tty`, `App.post` and `WithClipboard(fake)`; run the app on a `tcell.SimulationScreen` and touch widgets only through `QueueUpdate`.

## EXPLAIN (`e`)

`e` is a global key (`App.explainSelected`, `internal/view/app_explain.go`): it asks the active list view, or the front detail page, for a `view.ExplainTarget` through `view.Explainable`, and opens the `explain-detail` page (`view.NewExplainView`). Where nothing is `Explainable` it returns the event, so the Rules view's `e` (edit) still works. `Queries`, `Transactions`, `SlowQueries` and `*view.DetailView` (`DetailView.explain`, set by the query, transaction and slow-query detail constructors) implement it. The page fetches in a goroutine and renders through `QueueUpdateDraw`; `Stop` cancels the fetch. `*client.DB` is the default `view.Explainer`; specs use `WithExplainer(fake)`.

The statement is untrusted (it comes from `pg_stat_activity` / `pg_stat_statements`). `client.(*DB).Explain` has six independent layers, documented in the comment at the top of `internal/client/explain.go`; do not remove one because another exists, and do not add a way to pass options through:

1. `client.PlanExplain` refuses empty, hidden, other-database, truncated (`track_activity_query_size`), multi-statement (`sqlscan`) and non-plannable text without a round trip. Placeholders are found by `sqlscan`, never a regex.
2. `explainPrefix` is a fixed option allowlist by server version (no ANALYZE; `GENERIC_PLAN` from 16).
3. The extended protocol (`ExecParams`), which rejects several commands at Parse. `Conn.Exec` with no arguments uses the simple protocol: never send the statement through it. The one exception, `GENERIC_PLAN`, is Parsed with `Prepare` first (a bound value, even NULL, turns it into a custom plan).
4. `BEGIN READ ONLY` and `ROLLBACK` (`beginPlanning` / `rollback`), 5. `SET LOCAL statement_timeout` / `lock_timeout`, 6. a dedicated pool connection.

**Planning is not safe, and this is the invariant to keep:** the server evaluates `IMMUTABLE` functions while planning (also ones reached only through partial-index predicates, defaults, generated columns, constraints, views, RLS), those can call volatile code, and a read-only transaction does not stop `COPY ... TO PROGRAM` or other non-transactional effects. So: (a) never describe EXPLAIN as harmless or say volatile functions cannot run; (b) `client.ExplainEnv.Privileged` (`pg_has_role` for superuser / `pg_execute_server_program` / `pg_write_server_files`, true when it cannot be checked) makes `PlanExplain` refuse with `RefuseNeedsConfirmation` unless `ExplainRequest.ConfirmedRisk`; the UI asks first (`App.guardExplain`: probe through `Explainer.ExplainPrivileged` in a goroutine, then `showExplainConfirm`, default Cancel, asked on every press, never remembered); (c) `Explain` hijacks and closes the connection once planning was attempted (`explainOn` returns `tainted`), never `Release`s it; `explainOn` still ROLLBACKs, and `explain_layers_integration_test.go` checks that on a connection that outlives it; (d) `explain: off` (`config.ResolveExplain`, `view.WithExplain`) removes the key. Tests must never use `COPY ... TO PROGRAM`; `explain_risk_integration_test.go` pins the behavior with a session advisory lock.

`sqlscan` must agree with the server's lexer about where statements end. A `--` comment ends at `\n` or `\r`. Do not add a "transaction-control word" refusal over the scanned text: `COMMIT`, `END`, `ABORT` appear legitimately as identifiers and in `CASE ... END`. The independent guards are layer 3 (the server's Parse refuses several commands) and layer 4.

Errors are classified with `health.ClassifyPlan` (SQLSTATE only). Specs: `sqlscan_test.go`, `client/explain_test.go` (refusals, options per version), `client/explain_integration_test.go` (the whole stack against a server: injection, DML untouched, lock and statement timeouts, real truncation), `client/explain_layers_integration_test.go` (each layer alone, package `client`; `explainOn` leaves no open transaction), `client/explain_risk_integration_test.go` (what planning runs, who is privileged, the CR bypass), `config/config_explain_test.go`, `view/app_explain_test.go` (including the confirmation), `view/explain_test.go`. The residual risk is stated in `internal/client/explain.go`, `site/src/content/docs/explain.md` and the page footer; keep the three in step.

## Replication view

`:replication` (aliases `repl`, `wal`) is `view.Replication`, fed by `client.GetReplication` -> `*client.ReplicationStatus` (`InRecovery`, `Replicas`, `Slots`, and `Standby` only when in recovery). It polls every 5s. Each kind of row has a `view.pane` (a bordered table plus a footer of notes) stacked by a `view.paneStack`: `standby` (only on a standby), `replicas` (a primary's standbys, or a standby's cascaded ones) and `slots`. The page is the stack's `Primitive()` (`App.registerViews` uses `pagePrimitive`); `Table()` returns the pane with the cursor, and Tab / Shift-Tab move between panes. Row keys are `replica/<pid>`, `slot/<name>` and `standby`; selection is restored by key (`reselectKey`) within each pane. The pane/stack types are shared: a view with several kinds of rows should use them instead of one table with section rows (title and note rows widen the first column). Rules that matter when changing it:

- WAL lag is measured against `pg_current_wal_lsn()` on a primary and `pg_last_wal_receive_lsn()` on a standby (the former errors during recovery); the role comes from `pg_is_in_recovery()`, read in the same statement as `server_version_num` on every fetch (a pool outlives a pg_upgrade). Slot columns that only exist from Postgres 17 (`inactive_since`, `invalidation_reason`) are selected only when `server_version_num >= 170000`; everything else is the same on 14-18.
- NULL is not zero: lags are `*int64` / `*time.Duration`, nil renders `-`. A walsender whose `state` is NULL is `Hidden` (the role lacks `pg_read_all_stats`) and renders as `hidden` with the privilege hint. No walsenders and no slots on a primary is the "No replication configured" state, distinct from a failed fetch.
- `client.GetReplicationSlots` returns the slot list alone, sorted by retained WAL, for views that only need slots.
- Integration specs create physical slots (`pg_create_physical_replication_slot`) and drop them afterwards; they skip, never fail, when the server forbids it. A standby spec needs `TUSK_TEST_STANDBY_DSN` and skips without it. A replication-protocol connection (`replication=true`) is a walsender from connect and stands in for a standby.

## Maintenance view

`:maintenance` (aliases `vacuum`, `bloat`, `maint`) is `view.Maintenance`, fed by `client.GetMaintenance` -> `*client.MaintenanceStatus` (`Jobs`, `Databases`, `Tables`, `Holders`, `FreezeMaxAge`, `SeesAll`). It polls every 10s and is read-only. It uses the shared `paneStack` (panes `jobs`, `databases`, `holders`, `tables`); `tables` is the stack's `home`, so the cursor starts there. `OnSelectTable` makes Enter open `view.NewTableDetailView` as `maintenance-table-detail`, and `parentView()` maps the `maintenance-` prefix back to the tab. Row keys are `job/<pid>`, `db/<name>`, `holder/<kind>/<id>`, `table/<schema>.<name>`. Rules that matter when changing it:

- Thresholds live in pure helpers in `internal/render/maintenance.go` (`XIDLevel`, `DeadLevel`, `TableLevel`, `HolderLevel`): XID age warns at 50% and goes critical at 80% of the table's own `autovacuum_freeze_max_age` or of 2^31, whichever percentage is higher; dead tuples need at least 1000 and a ratio of 0.2 / 0.5.
- No bloat estimate is computed; Dead % comes from `pg_stat_user_tables` counters, which are NULL/0 on a fresh server.
- Holders are `session` (`backend_xmin`, excluding walsender, autovacuum worker, tusk's own pid and VACUUM backends), `prepared xact`, `slot xmin`, `slot catalog_xmin` and `standby feedback`, merged and sorted by age, capped at 10. Slots come from the same query as the replication view (`getSlots`), which now also carries `XminAge` / `CatalogXminAge`. A role without `pg_read_all_stats` sees NULL for other sessions, so `SeesAll` is false and the pane says so.
- Progress views report NULL `phase`/`relid` to unprivileged roles: render `hidden`, never 0. Tables are read from the connected database only; `Databases` covers all.
- Integration specs create their own tables, a slow `VACUUM` (cancelled with `pg_cancel_backend`), an open transaction and a prepared transaction (skipped on SQLSTATE 55000/0A000). Never assert on error text.

## Blocking view

`:blocking` (aliases `tree`, `blockers`) is its own registered view (`view.Blocking`), not a mode of Locks, because its rows, selection identity and drill-down differ and Locks keeps its terminate key. Locks are authoritative for edges (every blocker `pg_blocking_pids` reports); queries and transactions only enrich identity. Selection is restored by session identity (exact occurrence first, then the session, then the row position). The view has no cancel/terminate keys by design; Enter opens lock detail (waiter) or transaction/query detail (root) through `SetOnSelect`. `queryLocks` uses a LEFT JOIN on the blocker so PID 0 (prepared transaction) is kept.

## Demo mode (`--demo`, `tusk demo`)

`internal/demo.Sim` implements `client.Source`, so the real views, poller and rules engine run unchanged over it; there are no forked views. State is a function of the seed, the number of `Step`s and the actions applied: a virtual clock (`NewAt` anchors it, `NewSession` to the wall clock because views age rows against `time.Now`), reads never consume the rng, iteration is sorted by pid, and the scripted backends (`PIDHolder` 4301, `PIDSlow` 4201, waiters 4302-4304, `PIDVacuum` 4401) are `retired` when killed so they stay dead. `Drive` steps it in real time for a live session; specs step it by hand. `CancelQuery`/`TerminateBackend` act on the simulation. The session has `Demo: true` (DEMO badge), no config and an opener that refuses, so `:profile`/`:db` explain themselves. Rules are dry-run (`demo.Rules`). Nothing in `internal/demo` may import a network or driver package (a spec checks). `scripts/demo.tape` + `task demo:gif` render the GIF with vhs; the GIF is not committed.

## Rules engine

Every action except `*LogAction` is gated (`gated()` in `internal/rules/gate.go`, the only such predicate), so an executor the engine does not know fails closed. Gated actions pass guards first (`internal/rules/safety.go`): only `client backend`, protected roles/apps, and per-tick/per-minute caps, then the `ActionGate`, and a read-only engine refuses them; configured by profile `protect:` and `max_actions_per_*`. `NewEngine` takes functional options (`WithSafety`, `WithDirectory`, `WithClock`, `WithRetention`).

`Engine.Reload(rules, safety)` swaps both as one unit (`tuskd` SIGHUP calls it; an invalid `protect:` rejects the whole reload). It takes `tickMu`, so it waits for a running `Evaluate`: a tick never mixes configurations. The per-minute `actionWindow` lives on the engine, not in `Safety`, so history survives a swap; `Guards` swaps its `Safety` under its own lock and keeps its role cache. `UpdateRules` swaps rules only (the TUI rule editor).

Rules are defined in YAML config per-profile using CEL expressions. The engine evaluates them every 2s against a snapshot of queries, transactions, and locks. Violations are recorded with an append-only event log. Actions (terminate, cancel, log) can be automatic or manually triggered from the Activity pane.

CEL environments are typed per resource (`QueryEnv`, `TransactionEnv`, `LockEnv`) with fields mapped from the Go structs to `map[string]any` activations.

## Build and test

```bash
task build          # go build -o tusk ./cmd/tusk
task run            # build + run with dev profile
task db:up          # start local Postgres in Docker
task loadtest       # generate realistic load
task demo           # build + run against the simulated server
task demo:gif       # render assets/tusk-demo.gif with vhs (scripts/demo.tape)
task test           # run all tests with Ginkgo
task test:integration # include specs against a real Postgres (TUSK_TEST_DSN)
task check          # run vet + fmt check + tests
./tusk -P <profile> # run with a named profile
./tusk '<dsn>'      # run with a direct connection string
```

## Site and docs

User documentation is `site/src/content/docs`, an Astro Starlight site on the theme shared through the labs repository. Change a page in the same PR as the behavior it describes. Command help, CEL fields, starter rules and metrics are generated: run `task site:docs` after changing any of them. The same task fails when `config.md` leaves out a config key.

## Dependencies

- `rivo/tview` + `gdamore/tcell` — TUI framework
- `jackc/pgx/v5` — PostgreSQL driver and connection pool
- `google/cel-go` — Common Expression Language for rule evaluation
- `spf13/cobra` — CLI framework
- `gopkg.in/yaml.v3` — config parsing
