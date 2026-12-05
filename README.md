[![CI](https://github.com/Fraser-Isbester/tusk/actions/workflows/ci.yml/badge.svg)](https://github.com/Fraser-Isbester/tusk/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/fraser-isbester/tusk)](https://goreportcard.com/report/github.com/fraser-isbester/tusk)

# Tusk

A k9s-style terminal UI for real-time PostgreSQL monitoring and management. This is Not a database client, it's a tool for observing and acting on live database activity.

<p align="center">
  <img src="assets/tusk-queries-view.png" width="700" alt="Queries view" />
  <br/>
  <img src="assets/tusk-tx-detail.png" width="700" alt="Transaction detail" />
</p>

## Features

- **Live views** — Queries, transactions, sessions, locks, tables, indexes, blocking tree, slow statements, databases, roles, replication and maintenance with auto-refresh (2s by default, see `refresh_interval`)
- **Rules engine** — Define policy rules in YAML using [CEL](https://cel.dev/) expressions that evaluate against live database state
- **Violation tracking** — Audit log of rule violations with timestamped event lifecycle (detected → action → cooldown → closed)
- **Auto Remediation** — Automatically take actions on rule violations based on defined policies
- **Split-pane detail views** — Query detail with formatted SQL, transaction detail with query history, lock detail with blocker/blocked side-by-side
- **Interactive Activity pane** — Shows lock contention and rule violations per PID; Enter on a blocking PID navigates to its detail
- **Tab navigation** — Arrow keys cycle views, Tab cycles panes within detail views
- **Column sorting** — Shift+letter toggles sort on any column
- **Filtering** — `/` to filter any view, persists visually until cleared with Esc
- **EXPLAIN from the list** — `e` on a query, transaction or slow statement shows its plan (plain `EXPLAIN`, never `ANALYZE`), with the statement above it, planned in a read-only transaction that is rolled back; read the [risk](#the-risk-that-remains-explain-can-run-code) first
- **Copy to clipboard** — `y` copies the full SQL of a query, statement or transaction (the selected row elsewhere), `Y` the whole row or page as `Key: value` lines; works over SSH and tmux via OSC 52 (see [Copying](#copying-to-the-clipboard))

## Install

**From source:**
```bash
go install github.com/fraser-isbester/tusk/cmd/tusk@latest
```

**Pre-built binaries:** download from [GitHub Releases](https://github.com/fraser-isbester/tusk/releases).

## Usage

```bash
# Direct connection
tusk 'postgres://user:pass@localhost:5432/mydb'

# Using a profile
tusk -P production

# Refresh every 5s, overriding the profile's refresh_interval
tusk -P production --refresh 5s
```

`--refresh` takes a Go duration (`750ms`, `5s`, `1m`), must be at least `500ms`,
and works with a direct connection string too. It takes precedence over the
profile's `refresh_interval`.

**First run:** if no connection can be established — no config yet, an unknown
profile (`tusk -P nope`), or an unreachable database — tusk drops into an
interactive setup screen instead of erroring out. Enter a connection (or a
tunnel, see below), and tusk validates it and optionally saves it as a profile
so the next launch connects straight through.

## Demo mode

```bash
tusk --demo        # or: tusk demo
```

Runs the full TUI against a deterministic in-memory simulated server: no
database, no config file, nothing connects. The header and status bar carry a
`DEMO` badge. The scenario is scripted and seeded (`--demo-seed`, same seed and
same story) on a virtual clock: steady traffic, a slow analyst query, an
idle-in-transaction session holding locks with a chain of waiters behind it,
three dry-run rules recording violations, a running vacuum and wobbling
replication lag. Cancel and terminate act on the simulation, so killing the
blocker (`t` in Transactions) drains the chain. `:profile` and `:db` are not
available. The views are the real ones: the simulation implements the same
`db.Source` interface as the Postgres client.

<p align="center">
  <img src="assets/tusk-demo.gif" width="700" alt="Tour of tusk in demo mode" />
</p>

The GIF is rendered with [vhs](https://github.com/charmbracelet/vhs) by
`task demo:gif` (from `scripts/demo.tape`) and is not checked in yet.

## Daemon

`tuskd` runs a profile's rules engine headlessly — the same rules, evaluation, and
auto-remediation as the TUI, with no terminal UI. Use it to enforce rules continuously
in the background (e.g. under systemd).

**Install:**
```bash
go install github.com/fraser-isbester/tusk/cmd/tuskd@latest
```
(`tuskd` is also included in the [release archives](https://github.com/fraser-isbester/tusk/releases) alongside `tusk`.)

**Run:**
```bash
# Evaluate the profile's rules every 2s (default)
tuskd -P production

# Custom polling interval
tuskd -P production -i 5s
```

`tuskd` requires the selected profile to define at least one rule; it reads the same
`~/.config/tusk/config.yaml` as `tusk`, honors `readonly`/`dry_run`, and shuts down
cleanly on `SIGINT`/`SIGTERM`.

**systemd unit** (`/etc/systemd/system/tuskd.service`):
```ini
[Unit]
Description=Tusk rules daemon
After=network.target

[Service]
ExecStart=/usr/local/bin/tuskd -P production
Restart=on-failure
User=tusk

[Install]
WantedBy=multi-user.target
```

## Configuration

`~/.config/tusk/config.yaml`

```yaml
default_profile: dev

profiles:
  dev:
    url: "postgres://postgres:postgres@localhost:5432/mydb?sslmode=disable"
    rules:
      - name: kill-idle-in-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        dry_run: true

      - name: long-queries
        resource: query
        when: "state == 'active' && duration > duration('30s')"
        action: cancel
        cooldown: 1m
        dry_run: true

  production:
    host: db.example.com
    port: 5432
    user: monitor
    password: 'secret'
    database: prod
    readonly: true
    color: red             # makes this profile hard to mistake for dev
    refresh_interval: 5s   # default 2s, minimum 500ms
    rules:
      - name: idle-in-txn-5m
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        dry_run: true
```

### Profile display settings

| Field | Description |
|-------|-------------|
| `refresh_interval` | How often activity views, the header and the rules engine poll. Go duration, default `2s`, minimum `500ms` (tusk refuses to start with a lower value and names the profile). Slower views (tables and indexes every 30s, slow statements and roles every 10s, databases and replication every 5s, maintenance every 10s) keep their own cadence but never poll faster than this. Overridden by `--refresh`. |
| `color` | A color name (`red`, `darkorange`, ...) or `#RRGGBB`. Draws the profile name in the header and the status-bar view pill in that color, so a production profile is visually distinct. An invalid value is reported once at startup and the default colors are used. |
| `explain` | Profile-level or top level (a profile overrides the top level): `on` (default) or `off`. `off` removes `e`'s EXPLAIN and its hint. See [EXPLAIN](#explain). An unknown value is refused at startup and names the profile. |
| `clipboard` | Profile-level or top level (a profile overrides the top level): `auto` (default), `osc52`, `native` or `off`. See [Copying](#copying-to-the-clipboard). An unknown value is refused at startup and names the profile. |

### Rule fields

| Field | Description |
|-------|-------------|
| `resource` | `query`, `transaction`, or `lock` |
| `when` | CEL expression evaluated against the resource fields |
| `action` | `terminate`, `cancel`, or `log` |
| `cooldown` | Minimum interval between action firings per PID |
| `dry_run` | Record violations but don't execute the action |
| `readonly` | Profile-level: forces all rules to dry-run |

### CEL expression fields

**Query**: `pid`, `user`, `app`, `database`, `state`, `duration`, `wait_event_type`, `wait_event`, `query`, `blocked_by`, `query_id`, `route`, `controller`, `action_name`, `framework`

**Transaction**: `pid`, `user`, `app`, `database`, `state`, `xact_duration`, `query_duration`, `query`, `lock_count`

**Lock**: `blocked_pid`, `blocking_pid`, `blocked_user`, `blocking_user`, `blocked_app`, `blocking_app`, `lock_type`, `mode`, `wait_duration`

## Connecting to remote / VPC databases

Production and staging databases usually aren't reachable directly — they live
inside a VPC. A profile's `connect:` block tells tusk how to reach them, and tusk
establishes the tunnel itself (and tears it down on exit). This works for both
`tusk` and the `tuskd` daemon.

**Kubernetes port-forward** (e.g. Postgres in a GKE cluster) — tusk runs
`kubectl port-forward` for you:

```yaml
profiles:
  staging:
    connect:
      via: kube-port-forward
      context: gke_myproject_us-central1_staging   # optional; omit for current context
      namespace: databases
      target: svc/postgres                         # svc/pod/deployment/statefulset
      remote_port: 5432
      # local_port: 0   # 0 = auto-pick a free port
    user: readonly
    database: appdb
    sslmode: disable
```

**Arbitrary tunnel command** (`exec`) — the escape hatch for SSH bastions, the
Cloud SQL Auth Proxy, or anything else. `{local_port}` is substituted with an
auto-picked free port that tusk then connects to:

```yaml
profiles:
  bastion:
    connect:
      via: exec
      command: ["ssh", "-N", "-L", "{local_port}:db.internal:5432", "bastion.example.com"]
    user: readonly
    database: appdb
  cloudsql:
    connect:
      via: exec
      command: ["cloud-sql-proxy", "--port", "{local_port}", "myproj:us-central1:pg"]
    user: readonly
    database: appdb
```

For tunnel methods, credentials and the database name come from the profile
fields (`user`/`password`/`database`/`sslmode`); host and port are supplied by
the tunnel. The default method is `direct`, which uses `url`/fields as-is.
`kubectl` / `cloud-sql-proxy` / `ssh` must be on your `PATH`.

## Views

| Command | Description |
|---------|-------------|
| `:queries` | Active queries with duration, wait events, blocking info |
| `:transactions` | Active transactions sorted by age with lock counts |
| `:sessions` | Connections grouped by user, app, state |
| `:tables` | Table sizes, row counts, dead tuple %, vacuum stats |
| `:locks` | Blocked/blocking lock pairs |
| `:blocking` (`:tree`, `:blockers`) | Blocking tree: root blockers (sessions that block others and are not blocked) with the sessions stuck behind them. Roots read `blocks N, longest wait Xs`; idle-in-transaction roots are flagged `IDLE IN TXN`. `Enter` opens the lock detail for a waiter, or the transaction/query detail for a root |
| `:indexes` | Index scan counts and sizes |
| `:slow` (`:slowqueries`, `:statements`) | Top 50 statements by total time from `pg_stat_statements`, cluster-wide. `Enter` opens the full formatted query with calls, total/mean time, rows and shared-block stats |
| `:databases` (`:dbs`) | Databases with size and owner. `Enter` opens the queries view filtered to that database |
| `:roles` | Roles with superuser / create role / create db / login / connection limit. `Enter` opens the queries view filtered to that role |
| `:replication` (`:repl`, `:wal`) | On a primary: each standby (`pg_stat_replication`) with sent/written/flushed/replayed WAL lag in bytes and write/flush/replay lag in time, and every replication slot sorted by retained WAL. On a standby: WAL receiver status, received vs replayed WAL, replay delay and pause state. See below |
| `:maintenance` (`:vacuum`, `:bloat`, `:maint`) | Running VACUUM / ANALYZE / CREATE INDEX / CLUSTER with progress, database XID ages, the oldest xmin holders, and the tables that need vacuum (dead tuples, last vacuum, XID age against `autovacuum_freeze_max_age` and 2^31). `Enter` on a table opens its detail. Read-only |
| `:profile` (`:ctx`) | Pick a configured profile and reconnect to it; `:profile <name>` goes straight there. See [Switching profile or database](#switching-profile-or-database) |
| `:db` (`:database`) | Pick a database on the current server and reconnect to it with the same credentials; `:db <name>` goes straight there |
| `:rules` | Configured rules with violation counts |
| `:violations` | Violation audit log with event timeline |

### Switching profile or database

`:profile` (alias `:ctx`) opens a picker of the profiles in your config: name and
where each connects (`host:port/database`, or `via kube-port-forward svc/...`;
never a user name or password), the current one marked `●`. `:db` (alias
`:database`) lists the databases on the current server that accept connections
(`pg_database` where `datallowconn` and not a template). `Enter` switches, `Esc`
closes. `:profile prod` and `:db orders` skip the picker, and the command bar
completes the names (Tab or Enter picks the highlighted one). `:databases` /
`:dbs` is still the databases view; `:db` no longer is.

A switch is a whole-session swap. tusk first connects the new session (tunnel,
pool, ping) behind a "connecting" modal that `Esc` cancels; the current session
keeps running until that succeeds. If it fails, the error is shown, worded by the
same classifier as the status bar, and nothing has changed. If it succeeds, every
view, detail page and dialog (a pending confirmation included) is dropped, the
new session's views open on `queries`, and the old session is closed in the
background: poller and rules engine first, then the connection pool, then the
tunnel.

Nothing is carried over. The rules engine belongs to a profile: switching profile
stops the old engine and starts the new profile's rules with its own `readonly`
setting and an empty violation store. Switching database keeps the profile, so its
rules, `readonly` flag and tunnel stay and **the rules restart against the new
database** (they are written for the profile, so they follow it; the header shows
`db: <name>` next to the profile). The pause state, query history and header
statistics start fresh too. `--refresh` still overrides the interval.

### Blocking tree

`:blocking` answers "who is the root blocker and how much is stuck behind it?".
Each root is a session that holds a lock someone waits for while waiting for
nothing itself; its children are the sessions it blocks, recursively, with the
lock they wait for and for how long. The root row shows how many sessions it
holds up in total and the longest wait among them. Roots are ordered by that
count, then the longest wait, then PID. The tab count is the number of roots,
and the header shows `N blocked` while sessions wait on a lock.

- A session blocked by several sessions appears under each, expanded under the
  first; the repeats are dimmed. A blocking cycle (a deadlock in progress, or a
  snapshot taken mid-change) is broken at one session, shown twice and marked
  `CYCLE`.
- A prepared transaction holds locks without a backend; Postgres reports it as
  PID 0, shown as `prepared xact` (see `pg_prepared_xacts`). All prepared
  transactions share that one row.
- `/` keeps every session that matches plus the blockers above it. "No
  blocking" means no session is waiting; a failed fetch is marked on the border
  instead (`ERROR`, or `STALE` with the last good tree kept).
- The view is read-only: open a session with `Enter` and act from its detail
  view. Lock waits are timed from `pg_locks.waitstart`, so a session that ran a
  long statement before blocking is not credited with all of it.

### Replication

`:replication` follows what the server is. On a **primary** it lists one row per
walsender (application name, client, state, sync state, how many bytes behind
the primary's `pg_current_wal_lsn()` each of sent / written / flushed /
replayed is, and the write / flush / replay lag times) and then every slot of
`pg_replication_slots` with its retained WAL (the distance from `restart_lsn`
to the current position), `wal_status` and `safe_wal_size`. Slots are sorted by
retained WAL, largest first. An **inactive slot that retains WAL** is
highlighted (yellow, red from 1 GiB): it keeps that WAL on disk until someone
consumes it, which is how replication fills a disk. A slot that is `unreserved`
or `lost`, or invalidated, is red. On Postgres 17 and later the slot's
`inactive_since` and invalidation reason are shown too.

On a **standby** (`pg_is_in_recovery()`) the view shows the WAL receiver
(`pg_stat_wal_receiver`: status, primary, slot, last message), the WAL received
and replayed (`pg_last_wal_receive_lsn` / `pg_last_wal_replay_lsn`, never
`pg_current_wal_lsn()`), their gap, the replay delay and whether replay is
paused. The replay delay is the age of the last replayed commit, so it grows
while the primary is idle; a standby that has replayed everything it received
is marked `(idle?)` rather than reported as lagging. Walsenders and slots of a
cascading standby are listed too, measured against what this standby received.

A server with no standbys and no slots shows "No replication configured",
which is not an error; a failed fetch is marked on the border instead (`ERROR`,
or `STALE` with the last good rows kept). A role that is not a superuser or a
member of `pg_read_all_stats` (`pg_monitor`) sees only the pid of other roles'
walsenders; those rows read `hidden` rather than zeros, with a hint to grant the
role. The view is read-only and works on PostgreSQL 14 through 18.

### Maintenance

`:maintenance` answers "is vacuum keeping up, and what is stopping it?" in four
panes (Tab / Shift-Tab move between them):

- **Running maintenance**: every `pg_stat_progress_vacuum`, `_analyze`,
  `_create_index` and `_cluster` job, joined to `pg_stat_activity` for how long
  it has run, whether it is an autovacuum worker, and whether it is the
  anti-wraparound kind ("to prevent wraparound"). Progress is a bar where the
  phase has a block count. A role without `pg_read_all_stats` sees other
  roles' jobs with the phase shown as `hidden`, not as zero.
- **Database XID age**: `age(datfrozenxid)` of every database, as a percentage
  of `autovacuum_freeze_max_age` and of the 2^31 wraparound limit.
- **Oldest xmin holders**: what keeps vacuum from removing dead rows. Sessions
  with an open transaction or snapshot (`backend_xmin`), prepared transactions,
  replication slots (`xmin`, `catalog_xmin`) and standby feedback, oldest
  first. Autovacuum workers, walsenders and VACUUMs themselves are not listed.
  Each holder is measured as `age(xmin)`, so two holders from the same era may
  tie.
- **Tables**: from `pg_stat_user_tables`, sorted by XID age (the larger of the
  table and its TOAST table, against that table's own `autovacuum_freeze_max_age`
  when it is set) and then dead tuples. A table is highlighted when its XID age
  passes 50% (yellow) or 80% (red) of the freeze limit or of 2^31, or when it
  has at least 1000 dead tuples and they are 20% (yellow) or 50% (red) of its
  tuples. Dead % is `n_dead_tup / (n_live_tup + n_dead_tup)` from the
  statistics; tusk does not estimate table bloat. Only the first 100 tables are
  read. `Enter` opens the table detail; `Esc` returns here.

The view has no actions (no VACUUM, no terminate). It works on PostgreSQL 14
through 18; statistics-based columns read `-` until the server has collected
them.

### Slow statements

`:slow` needs the `pg_stat_statements` extension. Without it the view says how
to enable it instead of showing an empty table: add
`shared_preload_libraries = 'pg_stat_statements'` to `postgresql.conf`, **restart**
PostgreSQL (a reload is not enough), then run `CREATE EXTENSION pg_stat_statements;`
in the database tusk connects to. Managed services expose the preload through
their parameter groups or database flags. A server that merely lacks the
extension is not reported as a connection problem in the header.

Query text is the normalized text the server keeps (`$1` placeholders instead of
literals) and is shown in full in the detail page. The server hides the text of
other users' statements from roles that are neither superusers nor members of
`pg_read_all_stats`; those rows read `<insufficient privilege> (needs
pg_read_all_stats)`, and the fix is `GRANT pg_read_all_stats TO <role>;`.
Entries for databases that no longer exist show `-` as the `DB`. The view works
on PostgreSQL 14 through 18 (and on an older, not yet upgraded extension
version, via the pre-1.8 `total_time` columns). Databases and roles never
modify anything; there are no destructive actions in these three views.

## Key bindings

| Key | Action |
|-----|--------|
| `←` `→` | Switch views |
| `:` | Command prompt |
| `/` | Filter |
| `p` | Pause / resume the display (see below) |
| `r` | Refresh once, also while paused |
| `?` (or `h`) | Show / hide help |
| `Tab` | Cycle panes in detail view |
| `Enter` | Drill into detail / fire action |
| `Esc` | Back / clear filter |
| `Shift+letter` | Sort by column |
| `c` | Cancel query (in query detail) |
| `t` | Terminate backend (in query/transaction detail) |
| `y` | Copy the full SQL (query, statement, transaction, in a list or its detail), else the selected row |
| `Y` | Copy the whole row or page as `Key: value` lines, DSN-shaped passwords masked |
| `e` | Explain the statement (queries, transactions, slow statements and their detail pages) |
| `y` on the explain page | Copy the plan; `Y` copies statement, plan and the role / search_path it was planned under |
| `n` | New rule (in rules view) |
| `e` | Edit selected rule (in rules view; elsewhere `e` explains, see above) |
| `d` | Delete selected rule (in rules view) |
| `Space` | Toggle rule enabled/disabled (in rules view) |
| `q` | Quit |

### EXPLAIN

`e` on a query, a transaction, a slow statement, or any of their detail pages
opens a page with the statement above and its plan below (scrollable; `Tab`
moves between the panes, `y` copies the plan, `Esc` goes back). A transaction
explains its current (or, if idle, last) statement.

This is **plain `EXPLAIN` only, never `EXPLAIN ANALYZE`**: the statement is
planned, not run, so there are no actual times or row counts. The option list is
a fixed allowlist (`SETTINGS`, `FORMAT TEXT`, and `GENERIC_PLAN` where needed);
nothing from the statement can add to it.

The statement text comes from the monitored database, so it is treated as
untrusted. Handing it to `EXPLAIN` must never run it, and no single check is
trusted to guarantee that. Each of these layers stops execution on its own:

1. **Refusal before any round trip.** Text that is empty, hidden by the server
   (`<insufficient privilege>`), cut off, made of more than one statement, or not
   a statement `EXPLAIN` accepts is refused with an explanation. "Cut off" means
   exactly `track_activity_query_size` minus one bytes long (what
   `pg_stat_activity` keeps), or text that ends inside a string, quote, comment
   or parenthesis. "More than one statement" is decided by a lexical scanner
   that understands strings, `E''` escapes, quoted identifiers, dollar quotes and
   nested comments (and `standard_conforming_strings`), not a regular expression.
   `SELECT 1; CREATE TABLE x()` is refused whole, not trimmed to its first half.
2. **A fixed option list**, chosen by server version, so `ANALYZE` cannot be
   spelled.
3. **The extended protocol.** The text goes out as a single Parse message, and
   the server rejects more than one command in it. (For `$n` placeholders the
   same text is Parsed that way first, then run with the simple protocol, the
   only one that leaves `$n` unbound.)
4. **`BEGIN READ ONLY` ... `ROLLBACK`.** If a second statement reached the server
   anyway, a write fails with `25006`.
5. **`SET LOCAL statement_timeout` (5s) and `lock_timeout` (2s)**, so planning
   behind another session's lock gives up with an error instead of holding a
   connection.
6. **A connection of its own, destroyed afterwards.** Once planning has been
   attempted, success or failure, the connection is closed and never goes back
   to the pool: `ROLLBACK` ends the transaction but not session state (advisory
   locks, `set_config`, temporary objects), and code that ran while planning may
   have left some.

Layers 1 to 5 stop the statement you see from running. They do **not** make
planning safe: see the next two sections.

Parameter placeholders (`$1`, as in `:slow`, which shows normalized text) are
found with the same scanner, so `'$1'` in a string or comment does not count. On
**PostgreSQL 16 and newer** they are planned with `EXPLAIN (GENERIC_PLAN)`, which
shows the generic plan with the parameters unbound. On 14 and 15 the page says
"needs Postgres 16+ for parameterized statements"; there is nothing honest to
show without the values.

Other refusals and warnings:

- **Another database.** A statement that ran in a different database than tusk is
  connected to is refused (the tables are not there); reconnect to that database.
- **Role and `search_path`.** The plan is made with tusk's role and `search_path`,
  which may differ from the session that ran the statement, so names can
  resolve differently, or fail with "not found" or "permission denied". The
  footer shows which role and `search_path` the plan used.
- **Errors** are classified by SQLSTATE (never by message text) and shown in the
  plan pane, with the code. The server's own message is not shown: it can quote
  the statement or object names.

**Read-only profiles still allow `e`.** `readonly: true` limits rule actions; it
does not stop reads, and `EXPLAIN` here cannot write to tables. It is not safe
for the reason below, which `readonly` does not change.

#### The risk that remains: EXPLAIN can run code

`EXPLAIN` without `ANALYZE` does not run the statement, but it **plans** it, and
**planning evaluates functions, including ones that are not in the statement
text.** The planner folds calls to `IMMUTABLE` functions with constant
arguments (and, for estimates, `STABLE` ones), and it does so for expressions it
reads from the catalog: partial-index predicates, column defaults, generated
columns, check constraints, view and row-level-security expressions. Explaining
an innocent `SELECT * FROM orders WHERE id = 1` can therefore run a function
somebody attached to `orders`. Such a function can be declared `IMMUTABLE` and
call anything, including `VOLATILE` code.

A read-only transaction does not stop that code from doing what is not
transactional: `COPY ... TO PROGRAM`, advisory locks, `set_config`, calls out of
the database. **So `EXPLAIN` can run arbitrary code with tusk's privileges**: as
the database server's operating system user when tusk's role is a superuser or
can execute server programs. Tusk cannot tell a harmless function from a hostile
one. Planning also takes locks on the tables involved (hence the lock timeout).

What tusk does about it:

- **A privileged role must confirm, every time.** Before planning, tusk checks
  (`pg_has_role`) whether its role is a superuser or a member of
  `pg_execute_server_program` or `pg_write_server_files`. If it is, or if the
  check fails, `e` first shows a confirmation that states the risk; the default
  button is Cancel, and nothing is planned unless you choose Explain. Each press
  asks again; nothing is remembered. (The database layer refuses to plan for a
  privileged role without that confirmation, so a new caller cannot skip it.)
  A role that is neither keeps the one-key flow, and the footer still states
  the risk.
- **The connection is destroyed afterwards** (layer 6), so effects that outlive
  the transaction do not reach other users of tusk's pool. This limits the
  damage of leftover state; it does not undo what the code did.
- **You can turn it off.** `explain: off` (top level, or per profile; a profile
  overrides the top level; default `on`) removes the key and its hint. Use it
  for a profile that connects as a superuser to a database whose schema you do
  not control.

The footer of every plan says the same.

### Copying to the clipboard

`y` copies the most useful thing on screen and flashes `Copied N chars` in the
status bar:

| Where | `y` copies | `Y` copies |
|-------|-----------|-----------|
| Queries, transactions, slow statements (row or detail) | the full SQL, exactly as the server reports it (unformatted; for `:slow` the normalized text with `$1` placeholders) | the whole row or page as `Key: value` lines, SQL last and indented, ready for an incident channel |
| Lock detail | both sessions and their statements | the same |
| Any other view | the selected row as `Column: value` lines | the same |

How the text reaches the clipboard is the `clipboard` setting (top level of the
config, or per profile, which wins):

| Value | Behavior |
|-------|----------|
| `auto` (default) | The OSC 52 escape sequence, which your terminal turns into a clipboard write. This works over SSH, so it is the right default on a bastion. When tusk runs locally (no `SSH_*` variables) and a display is evident (`pbcopy` on macOS; `wl-copy` with `WAYLAND_DISPLAY`; `xclip` or `xsel` with `DISPLAY`) the native tool is run as well, because a terminal that ignores OSC 52 (GNOME Terminal) gives no sign of it. |
| `osc52` | OSC 52 only. |
| `native` | The first of `pbcopy`, `wl-copy`, `xclip`, `xsel` found on `PATH`, run directly (no shell) with the text on stdin and a 2s timeout. |
| `off` | No copying; `y` says so, and the hint is hidden. |

Things worth knowing:

- **tmux** needs `set -g set-clipboard on`; the default (`external`) refuses OSC 52 from programs inside tmux. Your outer terminal must allow it too (iTerm2: "Applications in terminal may access clipboard"; kitty `clipboard_control`; most others by default). GNU screen and terminals without OSC 52 support cannot receive it: use `native` locally.
- OSC 52 gives no acknowledgment, so a `Copied` message means tusk wrote the sequence, not that the terminal accepted it.
- Terminals cap the sequence (around 75 KB of base64). Longer text is cut at a character boundary, ends in a visible `-- [truncated by tusk: ...]` line, and the status bar says `truncated`. Nothing is dropped silently. Native tools copy everything.
- The text comes from the database, so it is untrusted: control characters (ESC, BEL and the other C0 controls except tab and newline, DEL, the C1 controls, carriage returns, bidi overrides) are removed before copying, so pasting into a shell cannot run an escape sequence.
- `y` copies SQL verbatim, which can contain whatever the application put in it. `Y` is meant to be shared and masks DSN-shaped passwords (`password=...`, `scheme://user:secret@host`). Tusk never copies its own connection string or profile password.

### Pausing

`p` freezes everything on screen: activity views stop updating, the header
stops polling the server, and the other views stop fetching. A red `PAUSED`
badge with the age of the data appears in the header and status bar, and the
hint changes from `<p>pause` to `<p>resume`. `r` fetches once and shows the
result without resuming; `p` again resumes and refreshes immediately.

Pausing does **not** pause the rules engine. Rules keep evaluating (and, unless
`dry_run`, acting) against live data in the background while the screen is
frozen, so you can read a busy screen without disabling enforcement. Violations
recorded meanwhile appear when you resume or refresh. Keys typed into the
`:` prompt, the `/` filter and the rule form are never treated as shortcuts.

### Connection health and errors

The status bar always says whether the data on screen can be trusted. A quiet
green `● ok` means every fetch is succeeding. `DEGRADED` (yellow) names the
resources whose fetches are failing (`locks`, `tables`, ...); `DISCONNECTED`
(red) means every fetch is failing. Both show `last good Ns ago`, and the
header adds the cause. It sits next to the `PAUSED` badge, so a paused screen
over a dead connection shows both. It recovers on its own as soon as fetches
succeed again; there is nothing to restart.

A view whose fetch fails never goes blank. It keeps the last good rows, turns
its border red and puts a one-line `STALE` title on it with the time the rows
were last good and the cause. If the very first load fails it shows `ERROR`
and a `Cannot load` row instead of an empty table, so a failure is never
mistaken for an idle server. Causes are worded from the error type or SQLSTATE,
for example:

| Cause | Shown |
| --- | --- |
| Permission denied (`42501`) | grant `pg_monitor` or `pg_read_all_stats` to the role |
| Connection refused, lost or server restarting | `connection refused` / `connection lost`, retrying |
| Timeout or `statement_timeout` | `timed out`, retrying |
| `pg_stat_statements` missing or not preloaded | add it to `shared_preload_libraries` and `CREATE EXTENSION` |
| Anything else | the raw error, one line, truncated, with passwords masked |

## Development

```bash
task db:up        # Start local Postgres in Docker
task run          # Build and run against local dev DB
task loadtest     # Generate realistic load (queries, transactions, locks, idle-in-txn)
```

### Testing
```bash
task test         # Run all tests with Ginkgo
task test:cover   # Run tests with coverage report
```
