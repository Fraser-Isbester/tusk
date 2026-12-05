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
| `cooldown` | Minimum interval between action firings per PID |
| `dry_run` | Record violations but don't execute the action |
| `readonly` | Profile-level: forces all rules to dry-run |

### CEL expression fields

**Query**: `pid`, `user`, `app`, `database`, `state`, `duration`, `wait_event_type`, `wait_event`, `query`, `blocked_by`, `query_id`, `route`, `controller`, `action_name`, `framework`

**Transaction**: `pid`, `user`, `app`, `database`, `state`, `xact_duration`, `query_duration`, `query`, `lock_count`

**Lock**: `blocked_pid`, `blocking_pid`, `blocked_user`, `blocking_user`, `blocked_app`, `blocking_app`, `lock_type`, `mode`, `wait_duration`

### Rules quick start

`tusk rules init` and `tusk rules validate` work offline: they read and write the config file but never connect to Postgres. `tusk rules test` connects only to read `pg_stat_activity` and `pg_locks`; it never acts.

```bash
# 1. Add the commented starter pack to a profile that has no rules yet
tusk rules init -P dev          # or: tusk rules init --print   (just print the YAML)

# 2. Check it (and any rules you edit later) compiles
tusk rules validate -P dev      # or --all for every profile

# 3. See what the rules would match right now, against the live database, without acting
tusk rules test -P dev          # or --rule NAME, --watch 30s, --format json

# 4. Run with the pack in dry-run mode and watch :rules for a few days
tusk -P dev

# 5. Happy with a rule? Delete its `dry_run: true` line to enable it for real.
```

`rules init` refuses to touch a profile that already has rules; use `--print` and merge by hand. Every starter rule ships with `dry_run: true` and a non-zero cooldown.

`rules validate` compiles every rule with the same CEL environments the engine uses and reports unknown resources or actions, CEL syntax/type errors (with position), non-bool expressions, bad or negative cooldowns and duplicate names as errors; a live `terminate` rule with no cooldown and constant `true`/`false` expressions as warnings; and disabled rules as info. Use it in CI:

```bash
tusk rules validate --all --strict --format json
```

| Flag | Meaning |
|------|---------|
| `-P, --profile` | Profile to validate (default: the default profile) |
| `--all` | Validate every profile |
| `--strict` | Warnings also fail the run |
| `--format human\|json` | Output format (default `human`) |

Exit codes: `0` no errors (and no warnings under `--strict`); `1` error findings (for `rules init`: refused because the profile already has rules); `2` usage error, unknown profile, or the config could not be loaded.

JSON output:

```json
{
  "ok": false,
  "strict": false,
  "profiles": [
    {
      "profile": "prod",
      "rules": 1,
      "findings": [
        {"rule": "broken", "severity": "error", "field": "when", "message": "ERROR: <input>:1:1: undeclared reference to 'nope' ..."}
      ]
    }
  ],
  "summary": {"errors": 1, "warnings": 0, "infos": 0}
}
```

#### Testing rules against the live database

`tusk rules test` evaluates a profile's rules once against the live database and prints, per rule, the sessions, transactions or locks it would act on, the action it would take, and the rule's `dry_run` and `cooldown` settings. It has no code path to an action: it reads three views of database state and nothing else. Rules are evaluated even when `enabled: false`, so you can test before enabling. CEL runtime errors (for example `int(app)` on a non-numeric application name), which the running engine silently counts as "no match", are reported as errors.

```bash
tusk rules test -P dev                              # one snapshot, all rules of the profile
tusk rules test -P dev --rule idle-in-transaction-5m  # only this rule (repeatable)
tusk rules test -P dev --watch 30s                  # sample at the profile's refresh_interval for 30s
tusk rules test -P dev 'postgres://host/db'         # rules from the profile, connection from the argument
```

| Flag | Meaning |
|------|---------|
| `-P, --profile` | Profile whose rules (and, absent a connection string, connection) to use |
| `--rule NAME` | Only test this rule; repeatable. An unknown name is a usage error |
| `--watch DURATION` | Take `DURATION / refresh_interval + 1` samples instead of one (the interval defaults to 2s); matches are de-duplicated by resource identity and counted per sample. Ctrl-C stops early and reports what was sampled |
| `--format human\|json` | Output format (default `human`) |

Exit codes: `0` the rules ran (matches are not an error); `1` a rule failed validation (it is reported and skipped; the rest are still evaluated) or had CEL evaluation errors; `2` usage error, unknown profile or rule, a profile with no rules, or the database could not be reached or read.

JSON output (stable; collections are always arrays, never `null`):

```json
{
  "ok": true,
  "profile": "dev",
  "ticks": 1,
  "interval_ms": 2000,
  "watch_ms": 0,
  "interrupted": false,
  "sampled_at": "2026-01-02T03:04:05Z",
  "rules": [
    {
      "name": "idle-in-transaction-5m",
      "resource": "transaction",
      "action": "terminate",
      "enabled": true,
      "dry_run": true,
      "cooldown": "5m",
      "status": "ok",
      "findings": [],
      "evaluated": 41,
      "match_count": 1,
      "matches": [
        {
          "resource": "transaction", "pid": 4242, "user": "app", "app": "orders_worker",
          "database": "shop", "state": "idle in transaction", "duration_ms": 412000,
          "query": "UPDATE orders SET ...", "ticks_matched": 1
        }
      ],
      "error_count": 0,
      "errors": []
    }
  ],
  "summary": {"rules": 6, "invalid": 0, "with_errors": 0, "with_matches": 1, "matches": 1}
}
```

- `ok` is `false` (exit `1`) when any rule is `invalid` or `error`. `status` is `ok`, `invalid` (failed validation, see `findings`, not evaluated) or `error` (evaluated, but CEL runtime errors occurred).
- `dry_run` is the effective value (a `readonly` profile forces it on). `cooldown` is `""` when unset.
- `ticks` is the number of samples taken; `evaluated` is the most resources evaluated in a single sample; `match_count` is distinct resources matched; each match's `ticks_matched` is the number of samples it appeared in. `duration_ms` is the transaction age for transaction rules, query duration for query rules, and lock wait for lock rules. `query` is whitespace-collapsed and truncated to 120 characters.
- Lock matches describe the blocked side (the PID the engine would act on) and add `blocking_pid` and `blocking_user`.
- `errors` holds at most 20 distinct samples (`pid`, `message`); `error_count` is the total across samples.

In the TUI, the rule editor (`n` / `e` in the `:rules` view) shows a live preview under the form: how many resources the expression would match right now, the first few rows, compile errors, and any CEL runtime errors. It re-evaluates as you type against the latest snapshot the app already has, without extra database queries and without blocking the UI. The pane needs roughly 31 terminal rows.

#### Starter rules

All starter rules are `dry_run: true`. The `user != '(system)'` clauses keep background workers (autovacuum, WAL senders) out of the rules. Lock rules act on the blocked PID, so they only log.

| Rule | Resource | Action | Cooldown | Why this threshold |
|------|----------|--------|----------|--------------------|
| `idle-in-transaction-5m` | transaction | terminate | 5m | Idle-in-transaction pins the xmin horizon (blocking vacuum) and holds locks. Five minutes is far beyond healthy think-time; only terminate ends an idle session. |
| `idle-in-transaction-holding-locks-1m` | transaction | log | 1m | Same state, but others may queue behind its locks, so flag it earlier. Log only; the 5m rule owns remediation. |
| `slow-query-30s` | query | log | 1m | Long for OLTP, normal for reports and migrations, so it only warns. |
| `long-running-query-5m` | query | cancel | 5m | Ten times the warning threshold. Cancel aborts the statement but keeps the connection. |
| `long-transaction-holding-locks-10m` | transaction | log | 10m | Busy long transactions with locks cause lock queues and bloat. Killing one rolls back its work, so log only. |
| `lock-wait-30s` | lock | log | 1m | Typical `lock_timeout` values are seconds; a 30s wait means no timeout is set or the blocker is long-lived. |

The pack is embedded in the binary from `internal/rules/starter.yaml`; it is also covered by a test that requires zero validation findings of any severity.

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
| `c` | Cancel query (in query detail) |
| `t` | Terminate backend (in query/transaction detail) |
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
