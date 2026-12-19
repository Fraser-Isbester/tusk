# TUI Reference: Views, Key Bindings, EXPLAIN & Clipboard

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
| `:replication` (`:repl`, `:wal`) | On a primary: each standby (`pg_stat_replication`) with sent/written/flushed/replayed WAL lag in bytes and write/flush/replay lag in time, and every replication slot sorted by retained WAL. On a standby: WAL receiver status, received vs replayed WAL, replay delay and pause state |
| `:maintenance` (`:vacuum`, `:bloat`, `:maint`) | Running VACUUM / ANALYZE / CREATE INDEX / CLUSTER with progress, database XID ages, the oldest xmin holders, and the tables that need vacuum (dead tuples, last vacuum, XID age against `autovacuum_freeze_max_age` and 2^31). `Enter` on a table opens its detail. Read-only |
| `:rules` | Configured rules with violation counts |
| `:violations` | Violation audit log with event timeline |
| `:profile` (`:ctx`) | Pick a configured profile and reconnect to it; `:profile <name>` goes straight there |
| `:db` (`:database`) | Pick a database on the current server and reconnect to it with the same credentials; `:db <name>` goes straight there |

### Switching profile or database

`:profile` (alias `:ctx`) opens a picker of the profiles in your config: name and where each connects (`host:port/database`, or `via kube-port-forward svc/...`; never a user name or password), the current one marked `●`. `:db` (alias `:database`) lists the databases on the current server that accept connections (`pg_database` where `datallowconn` and not a template). `Enter` switches, `Esc` closes. `:profile prod` and `:db orders` skip the picker, and the command bar completes the names (Tab or Enter picks the highlighted one). `:databases` / `:dbs` is still the databases view; `:db` no longer is.

A switch is a whole-session swap. tusk first connects the new session (tunnel, pool, ping) behind a "connecting" modal that `Esc` cancels; the current session keeps running until that succeeds. If it fails, the error is shown, worded by the same classifier as the status bar, and nothing has changed. If it succeeds, every view, detail page and dialog (a pending confirmation included) is dropped, the new session's views open on `queries`, and the old session is closed in the background: poller and rules engine first, then the connection pool, then the tunnel.

Nothing is carried over. The rules engine belongs to a profile: switching profile stops the old engine and starts the new profile's rules with its own `readonly` setting and an empty violation store. Switching database keeps the profile, so its rules, `readonly` flag and tunnel stay and **the rules restart against the new database** (they are written for the profile, so they follow it; the header shows `db: <name>` next to the profile). The pause state, query history and header statistics start fresh too. `--refresh` still overrides the interval.

### Blocking tree

`:blocking` answers "who is the root blocker and how much is stuck behind it?". Each root is a session that holds a lock someone waits for while waiting for nothing itself; its children are the sessions it blocks, recursively, with the lock they wait for and for how long. The root row shows how many sessions it holds up in total and the longest wait among them. Roots are ordered by that count, then the longest wait, then PID. The tab count is the number of roots, and the header shows `N blocked` while sessions wait on a lock.

- A session blocked by several sessions appears under each, expanded under the first; the repeats are dimmed. A blocking cycle (a deadlock in progress, or a snapshot taken mid-change) is broken at one session, shown twice and marked `CYCLE`.
- A prepared transaction holds locks without a backend; Postgres reports it as PID 0, shown as `prepared xact` (see `pg_prepared_xacts`). All prepared transactions share that one row.
- `/` keeps every session that matches plus the blockers above it. "No blocking" means no session is waiting; a failed fetch is marked on the border instead (`ERROR`, or `STALE` with the last good tree kept).
- The view is read-only: open a session with `Enter` and act from its detail view. Lock waits are timed from `pg_locks.waitstart`, so a session that ran a long statement before blocking is not credited with all of it.

### Replication

`:replication` follows what the server is. On a **primary** it lists one row per walsender (application name, client, state, sync state, how many bytes behind the primary's `pg_current_wal_lsn()` each of sent / written / flushed / replayed is, and the write / flush / replay lag times) and then every slot of `pg_replication_slots` with its retained WAL (the distance from `restart_lsn` to the current position), `wal_status` and `safe_wal_size`. Slots are sorted by retained WAL, largest first. An **inactive slot that retains WAL** is highlighted (yellow, red from 1 GiB): it keeps that WAL on disk until someone consumes it, which is how replication fills a disk. A slot that is `unreserved` or `lost`, or invalidated, is red. On Postgres 17 and later the slot's `inactive_since` and invalidation reason are shown too.

On a **standby** (`pg_is_in_recovery()`) the view shows the WAL receiver (`pg_stat_wal_receiver`: status, primary, slot, last message), the WAL received and replayed (`pg_last_wal_receive_lsn` / `pg_last_wal_replay_lsn`, never `pg_current_wal_lsn()`), their gap, the replay delay and whether replay is paused. The replay delay is the age of the last replayed commit, so it grows while the primary is idle; a standby that has replayed everything it received is marked `(idle?)` rather than reported as lagging. Walsenders and slots of a cascading standby are listed too, measured against what this standby received.

A server with no standbys and no slots shows "No replication configured", which is not an error; a failed fetch is marked on the border instead (`ERROR`, or `STALE` with the last good rows kept). A role that is not a superuser or a member of `pg_read_all_stats` (`pg_monitor`) sees only the pid of other roles' walsenders; those rows read `hidden` rather than zeros, with a hint to grant the role. The view is read-only and works on PostgreSQL 14 through 18.

### Maintenance

`:maintenance` answers "is vacuum keeping up, and what is stopping it?" in four panes (`Tab` / `Shift-Tab` move between them):

- **Running maintenance**: every `pg_stat_progress_vacuum`, `_analyze`, `_create_index` and `_cluster` job, joined to `pg_stat_activity` for how long it has run, whether it is an autovacuum worker, and whether it is the anti-wraparound kind ("to prevent wraparound"). Progress is a bar where the phase has a block count. A role without `pg_read_all_stats` sees other roles' jobs with the phase shown as `hidden`, not as zero.
- **Database XID age**: `age(datfrozenxid)` of every database, as a percentage of `autovacuum_freeze_max_age` and of the 2^31 wraparound limit.
- **Oldest xmin holders**: what keeps vacuum from removing dead rows. Sessions with an open transaction or snapshot (`backend_xmin`), prepared transactions, replication slots (`xmin`, `catalog_xmin`) and standby feedback, oldest first. Autovacuum workers, walsenders and VACUUMs themselves are not listed. Each holder is measured as `age(xmin)`, so two holders from the same era may tie.
- **Tables**: from `pg_stat_user_tables`, sorted by XID age (the larger of the table and its TOAST table, against that table's own `autovacuum_freeze_max_age` when it is set) and then dead tuples. A table is highlighted when its XID age passes 50% (yellow) or 80% (red) of the freeze limit or of 2^31, or when it has at least 1000 dead tuples and they are 20% (yellow) or 50% (red) of its tuples. Dead % is `n_dead_tup / (n_live_tup + n_dead_tup)` from the statistics; tusk does not estimate table bloat. Only the first 100 tables are read. `Enter` opens the table detail; `Esc` returns here.

The view has no actions (no VACUUM, no terminate). It works on PostgreSQL 14 through 18; statistics-based columns read `-` until the server has collected them.

### Slow statements

`:slow` needs the `pg_stat_statements` extension. Without it the view says how to enable it instead of showing an empty table: add `shared_preload_libraries = 'pg_stat_statements'` to `postgresql.conf`, **restart** PostgreSQL (a reload is not enough), then run `CREATE EXTENSION pg_stat_statements;` in the database tusk connects to. Managed services expose the preload through their parameter groups or database flags. A server that merely lacks the extension is not reported as a connection problem in the header.

Query text is the normalized text the server keeps (`$1` placeholders instead of literals) and is shown in full in the detail page. The server hides the text of other users' statements from roles that are neither superusers nor members of `pg_read_all_stats`; those rows read `<insufficient privilege> (needs pg_read_all_stats)`, and the fix is `GRANT pg_read_all_stats TO <role>;`. Entries for databases that no longer exist show `-` as the `DB`. The view works on PostgreSQL 14 through 18 (and on an older, not yet upgraded extension version, via the pre-1.8 `total_time` columns). Databases and roles never modify anything; there are no destructive actions in these three views.

## Key bindings

| Key | Action |
|-----|--------|
| `←` `→` | Switch views |
| `:` | Command prompt |
| `/` | Filter |
| `p` | Pause / resume the display |
| `r` | Refresh once, also while paused |
| `?` (or `h`) | Show / hide help |
| `Tab` | Cycle panes in detail view |
| `Enter` | Drill into detail / fire action |
| `Esc` | Back / clear filter |
| `Shift+letter` | Sort by column |
| `c` | Cancel the selected query, after confirming (queries view, query detail) |
| `t` | Terminate the selected session, after confirming (queries, transactions, locks, details) |
| `y` / `n` / `Esc` | In the confirmation: yes / no / dismiss. `Enter` presses the focused button (No by default) |
| `y` | Copy the full SQL (query, statement, transaction, in a list or its detail), else the selected row |
| `Y` | Copy the whole row or page as `Key: value` lines, DSN-shaped passwords masked |
| `e` | Explain the statement (queries, transactions, slow statements and their detail pages) |
| `y` on the explain page | Copy the plan; `Y` copies statement, plan and the role / search_path it was planned under |
| `n` | New rule (in rules view) |
| `e` | Edit selected rule (in rules view; elsewhere `e` explains) |
| `d` | Delete selected rule (in rules view) |
| `Space` | Toggle rule enabled/disabled (in rules view) |
| `q` | Quit |

## Cancel and terminate from the UI

`c` (cancel the query) and `t` (terminate the session) work from the queries, transactions and locks views and from every detail view, and pressing Enter on a violation in the Activity pane fires its `cancel` or `terminate` action. None of them sends anything until you confirm.

The confirmation shows what will be signaled: the action, PID, user, application, database, client address (when the view has it), state, how long the query or transaction has run, and the query on one truncated line. A terminate says it ends the session and rolls back its open transaction.

- `y` confirms; `n` and `Esc` dismiss. `Enter` presses the focused button, which starts on **No**, so Enter alone never kills; `Tab` or an arrow moves to **Yes**.
- What you confirm is what is sent. The target (PID, `backend_start`, and for a query or transaction its start) is captured from the row when you press the key and checked by the database in the same statement as the signal. If the session ran another query or transaction or went away while the dialog was open, nothing is signaled and the status line says the session or query has ended. Cancel and terminate on a queries row are pinned to the statement on the row, terminate on a transactions row to that transaction, and terminate on a locks row to the blocker's transaction (the one holding the lock). A session that has moved on to another statement or transaction is left alone. A row whose identity is hidden from the monitoring role (`pg_read_all_stats`), or that never had one (a history entry, a session that has run nothing), is refused with a message saying which.
- The guards are checked again when you confirm, and the database re-checks the session's `application_name` in the same statement as the signal: a session that took a protected name while the dialog was open is refused.
- One request is in flight at a time; another `c` or `t` is refused with a status message until the result is shown (and, with `confirm_kills: false`, for a second after it, so a held key does not walk down the list).
- The [safety guards](rules.md#safety-limits) apply to these keys too: a protected role or application, a session that is not a client backend, and tusk's own connections are refused with a message naming the guard, and no dialog opens.
- The result (sent, session or query ended, cannot verify identity, refused by a guard, insufficient privilege, or an error) appears in the status line and the view refreshes. The signal is sent in the background with a 10 second limit.
- `confirm_kills: false` on a profile skips the dialog for power users. The guards, the identity check and `readonly` still apply. There is no "don't ask again" prompt.

```yaml
profiles:
  staging:
    confirm_kills: false   # default: true
```

## EXPLAIN

`e` on a query, a transaction, a slow statement, or any of their detail pages opens a page with the statement above and its plan below (scrollable; `Tab` moves between the panes, `y` copies the plan, `Esc` goes back). A transaction explains its current (or, if idle, last) statement.

This is **plain `EXPLAIN` only, never `EXPLAIN ANALYZE`**: the statement is planned, not run, so there are no actual times or row counts. The option list is a fixed allowlist (`SETTINGS`, `FORMAT TEXT`, and `GENERIC_PLAN` where needed); nothing from the statement can add to it.

The statement text comes from the monitored database, so it is treated as untrusted. Handing it to `EXPLAIN` must never run it, and no single check is trusted to guarantee that. Each of these layers stops execution on its own:

1. **Refusal before any round trip.** Text that is empty, hidden by the server (`<insufficient privilege>`), cut off, made of more than one statement, or not a statement `EXPLAIN` accepts is refused with an explanation. "Cut off" means exactly `track_activity_query_size` minus one bytes long (what `pg_stat_activity` keeps), or text that ends inside a string, quote, comment or parenthesis. "More than one statement" is decided by a lexical scanner that understands strings, `E''` escapes, quoted identifiers, dollar quotes and nested comments (and `standard_conforming_strings`), not a regular expression. `SELECT 1; CREATE TABLE x()` is refused whole, not trimmed to its first half.
2. **A fixed option list**, chosen by server version, so `ANALYZE` cannot be spelled.
3. **The extended protocol.** The text goes out as a single Parse message, and the server rejects more than one command in it. (For `$n` placeholders the same text is Parsed that way first, then run with the simple protocol, the only one that leaves `$n` unbound.)
4. **`BEGIN READ ONLY` ... `ROLLBACK`.** If a second statement reached the server anyway, a write fails with `25006`.
5. **`SET LOCAL statement_timeout` (5s) and `lock_timeout` (2s)**, so planning behind another session's lock gives up with an error instead of holding a connection.
6. **A connection of its own, destroyed afterwards.** Once planning has been attempted, success or failure, the connection is closed and never goes back to the pool: `ROLLBACK` ends the transaction but not session state (advisory locks, `set_config`, temporary objects), and code that ran while planning may have left some.

Layers 1 to 5 stop the statement you see from running. They do **not** make planning safe: see the next section.

Parameter placeholders (`$1`, as in `:slow`, which shows normalized text) are found with the same scanner, so `'$1'` in a string or comment does not count. On **PostgreSQL 16 and newer** they are planned with `EXPLAIN (GENERIC_PLAN)`, which shows the generic plan with the parameters unbound. On 14 and 15 the page says "needs Postgres 16+ for parameterized statements"; there is nothing honest to show without the values.

Other refusals and warnings:

- **Another database.** A statement that ran in a different database than tusk is connected to is refused (the tables are not there); reconnect to that database.
- **Role and `search_path`.** The plan is made with tusk's role and `search_path`, which may differ from the session that ran the statement, so names can resolve differently, or fail with "not found" or "permission denied". The footer shows which role and `search_path` the plan used.
- **Errors** are classified by SQLSTATE (never by message text) and shown in the plan pane, with the code. The server's own message is not shown: it can quote the statement or object names.

**Read-only profiles still allow `e`.** `readonly: true` limits rule actions; it does not stop reads, and `EXPLAIN` here cannot write to tables. It is not safe for the reason below, which `readonly` does not change.

### The risk that remains: EXPLAIN can run code

`EXPLAIN` without `ANALYZE` does not run the statement, but it **plans** it, and **planning evaluates functions, including ones that are not in the statement text.** The planner folds calls to `IMMUTABLE` functions with constant arguments (and, for estimates, `STABLE` ones), and it does so for expressions it reads from the catalog: partial-index predicates, column defaults, generated columns, check constraints, view and row-level-security expressions. Explaining an innocent `SELECT * FROM orders WHERE id = 1` can therefore run a function somebody attached to `orders`. Such a function can be declared `IMMUTABLE` and call anything, including `VOLATILE` code.

A read-only transaction does not stop that code from doing what is not transactional: `COPY ... TO PROGRAM`, advisory locks, `set_config`, calls out of the database. **So `EXPLAIN` can run arbitrary code with tusk's privileges**: as the database server's operating system user when tusk's role is a superuser or can execute server programs. Tusk cannot tell a harmless function from a hostile one. Planning also takes locks on the tables involved (hence the lock timeout).

What tusk does about it:

- **A privileged role must confirm, every time.** Before planning, tusk checks (`pg_has_role`) whether its role is a superuser or a member of `pg_execute_server_program` or `pg_write_server_files`. If it is, or if the check fails, `e` first shows a confirmation that states the risk; the default button is Cancel, and nothing is planned unless you choose Explain. Each press asks again; nothing is remembered. (The database layer refuses to plan for a privileged role without that confirmation, so a new caller cannot skip it.) A role that is neither keeps the one-key flow, and the footer still states the risk.
- **The connection is destroyed afterwards** (layer 6), so effects that outlive the transaction do not reach other users of tusk's pool. This limits the damage of leftover state; it does not undo what the code did.
- **You can turn it off.** `explain: off` (top level, or per profile; a profile overrides the top level; default `on`) removes the key and its hint. Use it for a profile that connects as a superuser to a database whose schema you do not control.

## Copying to the clipboard

`y` copies the most useful thing on screen and flashes `Copied N chars` in the status bar:

| Where | `y` copies | `Y` copies |
|-------|-----------|-----------|
| Queries, transactions, slow statements (row or detail) | the full SQL, exactly as the server reports it (unformatted; for `:slow` the normalized text with `$1` placeholders) | the whole row or page as `Key: value` lines, SQL last and indented, ready for an incident channel |
| Lock detail | both sessions and their statements | the same |
| Any other view | the selected row as `Column: value` lines | the same |

How the text reaches the clipboard is the `clipboard` setting (top level of the config, or per profile, which wins):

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

## Pausing

`p` freezes everything on screen: activity views stop updating, the header stops polling the server, and the other views stop fetching. A red `PAUSED` badge with the age of the data appears in the header and status bar, and the hint changes from `<p>pause` to `<p>resume`. `r` fetches once and shows the result without resuming; `p` again resumes and refreshes immediately.

Pausing does **not** pause the rules engine. Rules keep evaluating (and, unless `dry_run`, acting) against live data in the background while the screen is frozen, so you can read a busy screen without disabling enforcement. Violations recorded meanwhile appear when you resume or refresh. Keys typed into the `:` prompt, the `/` filter and the rule form are never treated as shortcuts.

## Connection health and errors

The status bar always says whether the data on screen can be trusted. A quiet green `● ok` means every fetch is succeeding. `DEGRADED` (yellow) names the resources whose fetches are failing (`locks`, `tables`, ...); `DISCONNECTED` (red) means every fetch is failing. Both show `last good Ns ago`, and the header adds the cause. It sits next to the `PAUSED` badge, so a paused screen over a dead connection shows both. It recovers on its own as soon as fetches succeed again; there is nothing to restart.

A view whose fetch fails never goes blank. It keeps the last good rows, turns its border red and puts a one-line `STALE` title on it with the time the rows were last good and the cause. If the very first load fails it shows `ERROR` and a `Cannot load` row instead of an empty table, so a failure is never mistaken for an idle server. Causes are worded from the error type or SQLSTATE, for example:

| Cause | Shown |
| --- | --- |
| Permission denied (`42501`) | grant `pg_monitor` or `pg_read_all_stats` to the role |
| Connection refused, lost or server restarting | `connection refused` / `connection lost`, retrying |
| Timeout or `statement_timeout` | `timed out`, retrying |
| `pg_stat_statements` missing or not preloaded | add it to `shared_preload_libraries` and `CREATE EXTENSION` |
| Anything else | the raw error, one line, truncated, with passwords masked |
