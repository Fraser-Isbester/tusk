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

- **Live views** — Queries, transactions, sessions, locks, tables, indexes with 2s auto-refresh
- **Rules engine** — Define policy rules in YAML using [CEL](https://cel.dev/) expressions that evaluate against live database state
- **Violation tracking** — Audit log of rule violations with timestamped event lifecycle (detected → action → cooldown → closed)
- **Auto Remediation** — Automatically take actions on rule violations based on defined policies
- **Split-pane detail views** — Query detail with formatted SQL, transaction detail with query history, lock detail with blocker/blocked side-by-side
- **Interactive Activity pane** — Shows lock contention and rule violations per PID; Enter on a blocking PID navigates to its detail
- **Tab navigation** — Arrow keys cycle views, Tab cycles panes within detail views
- **Column sorting** — Shift+letter toggles sort on any column
- **Filtering** — `/` to filter any view, persists visually until cleared with Esc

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
```

**First run:** if no connection can be established — no config yet, an unknown
profile (`tusk -P nope`), or an unreachable database — tusk drops into an
interactive setup screen instead of erroring out. Enter a connection (or a
tunnel, see below), and tusk validates it and optionally saves it as a profile
so the next launch connects straight through.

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

`~/.config/tusk/config.yaml`. The file is read strictly: an unknown key is a load error that names the key, its line and the profile (with a "did you mean" hint), so a typo such as `read_only: true` cannot silently leave a profile writable. Older configs with keys tusk never read now need those keys removed.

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
    rules:
      - name: idle-in-txn-5m
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        dry_run: true
```

### Rule fields

| Field | Description |
|-------|-------------|
| `resource` | `query`, `transaction`, or `lock` |
| `when` | CEL expression evaluated against the resource fields |
| `action` | `terminate`, `cancel`, or `log` |
| `cooldown` | Minimum interval between action firings per target (backend, plus transaction or query) |
| `dry_run` | Record violations but don't execute the action |
| `readonly` | Profile-level: no cancel or terminate by any path (see [Read-only profiles](#read-only-profiles)) |
| `confirm_kills` | Profile-level: `false` skips the confirmation for `c` and `t` (default `true`, see [Cancel and terminate from the UI](#cancel-and-terminate-from-the-ui)) |

Actions are verified against the backend's `backend_start` (and the transaction or query's start) before signaling, so the connecting role needs `pg_read_all_stats` (or `pg_monitor`) to see those for other users' sessions, plus `pg_signal_backend` (or superuser) to signal them. Without it, actions are skipped and logged rather than sent.

### Cancel and terminate from the UI

`c` (cancel the query) and `t` (terminate the session) work from the queries, transactions and
locks views and from every detail view, and pressing Enter on a violation in the Activity pane
fires its `cancel` or `terminate` action. None of them sends anything until you confirm.

The confirmation shows what will be signaled: the action, PID, user, application, database, client
address (when the view has it), state, how long the query or transaction has run, and the query on
one truncated line. A terminate says it ends the session and rolls back its open transaction.

- `y` confirms; `n` and `Esc` dismiss. `Enter` presses the focused button, which starts on **No**, so
  Enter alone never kills; `Tab` or an arrow moves to **Yes**.
- What you confirm is what is sent. The target (PID, `backend_start`, and for a query or transaction its
  start) is captured from the row when you press the key and checked by the database in the same
  statement as the signal. If the session ran another query or transaction or went away while the dialog
  was open, nothing is signaled and the status line says the session or query has ended.
  Cancel and terminate on a queries row are pinned to the statement on the row, terminate on a
  transactions row to that transaction, and terminate on a locks row to the blocker's transaction (the
  one holding the lock). A session that has moved on to another statement or transaction is left alone.
  A row whose identity is hidden from the monitoring role (`pg_read_all_stats`), or that never had one
  (a history entry, a session that has run nothing), is refused with a message saying which.
- The guards are checked again when you confirm, and the database re-checks the session's
  `application_name` in the same statement as the signal: a session that took a protected name while
  the dialog was open is refused.
- One request is in flight at a time; another `c` or `t` is refused with a status message until the
  result is shown (and, with `confirm_kills: false`, for a second after it, so a held key does not
  walk down the list).
- The guards below apply to these keys too: a protected role or application, a session that is not a
  client backend, and tusk's own connections are refused with a message naming the guard, and no
  dialog opens.
- The result (sent, session or query ended, cannot verify identity, refused by a guard, insufficient
  privilege, or an error) appears in the status line and the view refreshes. The signal is sent in the
  background with a 10 second limit.
- `confirm_kills: false` on a profile skips the dialog for power users. The guards, the identity check and
  `readonly` still apply. There is no "don't ask again" prompt.

```yaml
profiles:
  staging:
    confirm_kills: false   # default: true
```

### Read-only profiles

`readonly: true` on a profile (or `tusk --readonly` for an ad-hoc connection string) means
tusk never cancels a query or terminates a backend through that connection, by any path:

- the `c` and `t` keys in the list and detail views show "profile is read-only" instead of opening a confirmation, and their hints are dimmed;
- rule actions `cancel` and `terminate` are forced to `dry_run`: violations are recorded and annotated, nothing is sent;
- firing a `cancel` or `terminate` action by hand from the Activity pane is refused, and the refusal is logged on the violation as `blocked by guard readonly`;
- the database layer itself refuses to send the signal functions (`db.ErrReadOnly`), so a code path that forgot to check is still blocked;
- the header shows a `READONLY` badge, and `tuskd` logs at startup that the profile is readonly and every action is a dry-run.

Still allowed: everything that reads (all views, violations, the dry-run annotations) and `log` actions, which only write a log line, including when fired manually.

What it does not do: it is a check inside tusk, not a database privilege restriction. It does not
stop another client using the same credentials, and it does not rely on `default_transaction_read_only`
or session settings, which do not block `pg_cancel_backend` / `pg_terminate_backend`. Inside tusk the check is structural (every signal goes through one guarded function, and a test enforces that on the source), but it covers tusk's own code only. For a hard guarantee,
also connect as a role that is not a superuser and has not been granted `pg_signal_backend`, so the server refuses the
signal whatever tusk does. (Seeing other users' session details still needs `pg_read_all_stats` or `pg_monitor`, which do not allow signaling.)

### CEL expression fields

**Query**: `pid`, `user`, `app`, `database`, `state`, `backend_type`, `duration`, `wait_event_type`, `wait_event`, `query`, `blocked_by`, `query_id`, `route`, `controller`, `action_name`, `framework`

**Transaction**: `pid`, `user`, `app`, `database`, `state`, `backend_type`, `xact_duration`, `query_duration`, `query`, `lock_count`

**Lock**: `blocked_pid`, `blocking_pid`, `blocked_user`, `blocking_user`, `blocked_app`, `blocking_app`, `blocked_backend_type`, `blocking_backend_type`, `lock_type`, `mode`, `wait_duration`

### Safety limits

A loose rule must not be able to take down the database, so `cancel` and `terminate` are
fenced in by guards that run in the engine just before an action executes, for automatic
and manual (Activity pane) actions alike. They never apply to the `log` action.
A guarded action is not executed: the violation is still recorded, with an `action skipped`
event that names the guard (`action skipped: blocked by guard <name>: <why>`).

| Guard | Applies when | Configurable |
|-------|--------------|--------------|
| `backend_type` | the session is not a `client backend` (autovacuum, walsender, background and parallel workers, checkpointer, ...). A parallel worker is skipped on purpose: cancel its leader, a client backend, and the workers stop with it. An unknown type (hidden from a role without `pg_read_all_stats`) is skipped too. | no |
| `protect.self` | the session is one of tusk's own connections (application_name `tusk`, or a PID of tusk's pool) | no |
| `protect.superusers` | the session's role has `rolsuper` | `superusers: false` |
| `protect.replication` | the session's role has `rolreplication` | `replication: false` |
| `protect.users` | the role name is listed (exact match) | `users: [...]` |
| `protect.apps` | `application_name` matches a listed pattern (`*` matches any run of characters) | `apps: [...]` |
| `role_lookup` | role attributes could not be read, or the role is unknown (fails closed) | no |
| `max_actions_per_tick` / `max_actions_per_minute` | more actions than allowed would execute (see below) | profile keys |

```yaml
profiles:
  production:
    protect:
      superusers: true            # default true
      replication: true           # default true
      users: [rds_superuser_user] # extra role names
      apps: ["pg_dump", "pgbackrest*"]
    max_actions_per_tick: 5       # default 5, 0 = unlimited
    max_actions_per_minute: 30    # default 30, 0 = unlimited
```

**Defaults apply when the block is absent.** Existing configs whose rules target sessions
of superusers or replication roles stop acting on them after upgrading; set
`protect: {superusers: false}` to restore the old behavior. The active protections are
logged at startup. `protect.self` cannot be disabled (the config is rejected). Managed
services' admin roles (`rds_superuser`, `cloudsqlsuperuser`) are not `rolsuper`: list the
roles that carry them under `users:`. Role attributes are read from `pg_roles` and
refreshed about once a minute; if they cannot be read, cancel and terminate are skipped.

**Caps.** At most `max_actions_per_tick` (per 2s evaluation) and `max_actions_per_minute`
(sliding window) cancel/terminate actions run across all rules. Over the cap, the least recently
attempted violations go first (so ones a cancel does not end cannot starve the rest); the rest get an `action skipped` event and a single warning is logged
per tick. They keep their cooldown free and are retried on later ticks. Manual actions are
not capped, but are refused on protected sessions (there is no way to override a guard from
the UI), and `c`/`t` in the views are refused the same way.

Client backend, superuser and replication checks are repeated inside the signal statement itself, so a role altered since its attributes were last read is still not signaled; actions that signal nothing (target gone, guard refused) do not count against the caps.

**Dry-run.** Guards do not skip dry-run actions, since nothing runs; instead the violation
gets `dry-run: would be blocked by guard <name>: <why>`, so you can see a rule's effect
before arming it.

For a `lock` rule the action targets the blocked backend, so the guards check the blocked
side (`blocked_backend_type`, `blocked_user`, `blocked_app`).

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
| `:indexes` | Index scan counts and sizes |
| `:rules` | Configured rules with violation counts |
| `:violations` | Violation audit log with event timeline |

## Key bindings

| Key | Action |
|-----|--------|
| `←` `→` | Switch views |
| `:` | Command prompt |
| `/` | Filter |
| `Tab` | Cycle panes in detail view |
| `Enter` | Drill into detail / fire action |
| `Esc` | Back / clear filter |
| `Shift+letter` | Sort by column |
| `c` | Cancel the selected query, after confirming (queries view, query detail) |
| `t` | Terminate the selected session, after confirming (queries, transactions, locks, details) |
| `y` / `n` / `Esc` | In the confirmation: yes / no / dismiss. `Enter` presses the focused button (No by default) |
| `n` | New rule (in rules view) |
| `e` | Edit selected rule (in rules view) |
| `d` | Delete selected rule (in rules view) |
| `Space` | Toggle rule enabled/disabled (in rules view) |
| `q` | Quit |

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
