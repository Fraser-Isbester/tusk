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

**Homebrew** (available from the next release):
```bash
brew install --cask fraser-isbester/tap/tusk
```

**Debian / Ubuntu / Fedora / RHEL:** download the `.deb` or `.rpm` from
[GitHub Releases](https://github.com/fraser-isbester/tusk/releases) and install it
(`sudo apt install ./tusk_*.deb` or `sudo dnf install ./tusk_*.rpm`). Both include
`tusk`, `tuskd`, and a `tuskd.service` systemd unit (not enabled automatically; see
[Daemon](#daemon)).

**Windows:** download the `.zip` (amd64 or arm64) from
[GitHub Releases](https://github.com/fraser-isbester/tusk/releases) and put `tusk.exe`
on your `PATH`. The config lives at `%USERPROFILE%\.config\tusk\config.yaml`.

**From source:**
```bash
go install github.com/fraser-isbester/tusk/cmd/tusk@latest
```

**Pre-built binaries (tar.gz):** [GitHub Releases](https://github.com/fraser-isbester/tusk/releases).

## Usage

```bash
# Direct connection
tusk 'postgres://user:pass@localhost:5432/mydb'

# Using a profile
tusk -P production

# Print the version
tusk --version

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
so the next launch connects straight through. When it saves a profile that has
no rules yet, setup also adds the starter rule pack (see `tusk rules init`),
every rule `dry_run: true`, unless you untick **Add starter rules**. The rules
take effect from the next launch.

## Required privileges

tusk works with any role that can connect, but without extra privileges
PostgreSQL hides data from it: for other users' sessions `pg_stat_activity`
returns NULL query text, state and timestamps unless the role has
`pg_read_all_stats`, and `pg_cancel_backend` / `pg_terminate_backend` fail
unless the role has `pg_signal_backend`. A minimal-privilege monitoring role:

```sql
CREATE ROLE tusk LOGIN;
GRANT pg_monitor TO tusk;          -- includes pg_read_all_stats
GRANT pg_signal_backend TO tusk;   -- only needed to cancel/terminate sessions
```

`pg_signal_backend` cannot signal sessions owned by superusers; only a
superuser can. Omit the second grant for a strictly read-only role (rules with
`cancel`/`terminate` actions then fail; use `log` actions or dry-run).
`pg_stat_statements` additionally needs `shared_preload_libraries` and
`CREATE EXTENSION pg_stat_statements;` in the database you connect to.

Check what a connection can do with:

```bash
tusk doctor -P production          # or: tusk doctor 'postgres://...'
tusk doctor --format json ...      # machine-readable
```

It prints a pass/fail line per feature with the exact `GRANT` that fixes it.
Exit status is 0 when fully capable, 1 when degraded, 2 when it cannot connect.
The TUI shows a one-time notice on startup when the role is limited, and
`tuskd` logs a warning (and names any enabled cancel/terminate rules that
cannot work) at startup. Neither refuses to run.

Hosted PostgreSQL services often restrict superuser access and how roles are
granted; check your provider's documentation for how to grant these roles.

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

# Expose metrics and health endpoints on localhost
tuskd -P production --listen 127.0.0.1:9187
```

`tuskd` requires the selected profile to define at least one rule; it reads the same
config file as `tusk` (`--config <path>`, else `$TUSK_CONFIG`, else
`~/.config/tusk/config.yaml`; both binaries accept `--config`), honors `readonly`/`dry_run`, and shuts down
cleanly on `SIGINT`/`SIGTERM`.

**Audit log and logging:**

| Flag | Default | Meaning |
|---|---|---|
| `--audit-file <path>` | `-` (stdout) | Append one JSON object per violation event to `path` (created `0600`); `-` writes to stdout. |
| `--audit-required` | off | Fail closed: never send a `cancel` or `terminate` unless its intent was first durably written to the audit file (see [Fail-closed auditing](#fail-closed-auditing)). Requires `--audit-file`. |
| `--log-format text\|json` | `text` | Format of operational logs, which go to stderr. |

Every violation event (`detected`, `action`, `cooldown`, `sent`, `error`, `skipped`, `closed`) is audited,
including dry-run actions that were not executed:

```json
{"time":"2026-01-02T03:04:05.123456789Z","seq":12,"violation_id":3,"kind":"sent","message":"executed terminate on PID 4242","rule":"kill-idle-in-txn","resource":"transaction","pid":4242,"action":"terminate","dry_run":false,"user":"app","app":"billing","database":"prod","client_addr":"10.0.0.7","state":"idle in transaction","query":"SELECT 1"}
```

- `seq` increases across all events of a run and is the authoritative order (lines can be written out
  of order when a manual action races the evaluation loop); `violation_id` correlates the events of
  one violation. Both restart from 1 when `tuskd` restarts.
- `dry_run` is true when the rule is dry-run and this event's action was therefore suppressed. Actions
  triggered manually from the TUI run even for dry-run rules; those events carry `"manual":true` and
  `"dry_run":false`.
- Resource context fields (`user`, `app`, `database`, `client_addr`, `state`, `query`) are omitted when
  empty; lock violations carry `blocking_pid`. `query` is truncated to 1024 characters.
- Auditing is best-effort: if the sink fails (disk full, closed pipe) the daemon keeps enforcing, logs
  the failure to stderr at most once a minute, and logs `audit recovered` with the number of lost events
  when writes succeed again. `--audit-required` turns this into fail-closed behavior (below). With
  stdout auditing, a reader that closes the pipe terminates `tuskd`.
- `sent`, `error` and `closed` events are fsynced to the audit file; `sent` and `error` are also logged
  to stderr. `log` rules write an event to the audit stream instead of a stderr line.
- On `SIGHUP`, `tuskd` reopens the audit file. With logrotate's rename-based rotation, the `postrotate` script sends HUP and `tuskd` starts writing to the new file (see [Reloading](#reloading-config-and-log-rotation)).

#### Fail-closed auditing

With `--audit-required`, `tuskd` sends no `cancel` or `terminate` unless it first wrote an `intent`
record for that action to the audit file and fsynced it. If the write or the fsync fails, the action is
not sent.

```json
{"time":"2026-01-02T03:04:05.1Z","seq":11,"violation_id":3,"kind":"intent","message":"intent to terminate","rule":"kill-idle-in-txn","resource":"transaction","pid":4242,"action":"terminate","dry_run":false,"user":"app","app":"billing","database":"prod","state":"idle in transaction","query":"SELECT 1","backend_start":"2026-01-02T01:00:00Z","xact_start":"2026-01-02T02:50:00Z"}
```

An `intent` has the same fields as other records, plus `backend_start` (and `xact_start` for
transactions) so a recycled PID is distinguishable. All other record shapes are unchanged. Its `seq` is
lower than the `action` and `sent`/`error` records of the same attempt.

**What "durable" means.** The record was `write`n and `fsync`ed on the local audit file, and both calls
returned success. It is not replicated, and it is only as durable as the filesystem and device under the
file. Only `cancel` and `terminate` are gated, whether triggered by a rule or manually; `log` actions and
dry-run firings send nothing and are never blocked.

**Failure behavior.**

- `--audit-required` without `--audit-file` (or with `-`) is a startup error. A file that cannot be
  opened at startup is fatal, with or without the flag.
- A refused action is recorded once as a `skipped` event ("blocked by action gate: ...") when the audit
  log accepts it, logged as `action blocked`, and counted as `tuskd_actions_total{result="blocked_audit"}`
  on every attempt. Its `cooldown` is not consumed, so it is retried on the next tick (and the violation
  keeps matching) until the audit log recovers.
- While the audit log is failing, `tuskd` does not touch it for every action: it refuses immediately and
  probes with a real write at most once every 5 seconds. The first successful write and fsync restore
  health and authorize that action; no restart is needed. Only a successful fsync clears a failed fsync.
- Each transition logs one line (`audit log unhealthy` with the error, `audit log healthy again`), not
  one per action. `tuskd_audit_healthy` is 0 while unhealthy and `/readyz` returns `503` ("audit log
  unhealthy, actions are blocked") so an orchestrator can see it.
- A failed `SIGHUP` reopen of the audit file (for example the directory was rotated away) makes the
  daemon unhealthy and blocks actions, rather than writing to a file that may no longer exist; it
  recovers on a later `SIGHUP` whose reopen succeeds. `tuskd` keeps running throughout.
- Detection, cooldown bookkeeping and notifications continue while actions are blocked.

**Finding actions with no recorded outcome.** Every attempt that passes the gate writes an `intent`
and then, after the action returns, exactly one `sent` or `error` with the same `violation_id`. A
consumer finds attempts without an outcome by matching, per `violation_id`, each `intent` to the first
later (by `seq`) `sent` or `error` record; an `intent` with none, and no later `intent` for that
violation after it, is an action whose outcome was never recorded.

**Residual window.** The intent is durable before the action, but the outcome is not: if `tuskd` crashes
(or the host loses power) after the intent and after the action was sent but before the `sent`/`error`
record is written, the log holds an `intent` with no outcome even though the backend was terminated or
cancelled. Treat a dangling `intent` as "may have happened". Conversely, an `intent` can precede an
action that then fails or is never sent. If the `sent`/`error` record cannot be written, the daemon
becomes unhealthy and blocks later actions. Writes that fail after an fsync error may have lost earlier,
not-yet-flushed records on some filesystems; treat a failed fsync as a possible gap in the log.

**Metrics and health:**

| Flag | Default | Meaning |
|---|---|---|
| `--listen <addr>` | empty (disabled) | Serve `/metrics`, `/healthz` and `/readyz` on this address, e.g. `127.0.0.1:9187`. A bind failure aborts startup. |

There is no TLS or authentication. Bind to localhost or a private interface, never a public one.

| Endpoint | Meaning |
|---|---|
| `GET /metrics` | Prometheus text exposition format 0.0.4. |
| `GET /healthz` | `200` while the process is up (liveness). |
| `GET /readyz` | `200` only if the last evaluation tick fetched queries, transactions and locks successfully and finished within the last `max(3 x interval, 10s)` (and, with `--audit-required`, the audit log is healthy); otherwise `503` with a one-line reason. This is how you tell a daemon that is alive but blind (database unreachable, fetch failing, loop stuck) from a healthy one. |

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `tuskd_build_info` | gauge | `version`, `commit` | Always 1. |
| `tuskd_evaluations_total` | counter | | Ticks completed, including ticks with failed fetches. |
| `tuskd_evaluation_duration_seconds` | histogram | | Fetch plus rule evaluation time per tick. |
| `tuskd_last_evaluation_timestamp_seconds` | gauge | | When the last tick completed. |
| `tuskd_last_successful_evaluation_timestamp_seconds` | gauge | | When the last tick completed with all three fetches succeeding. |
| `tuskd_fetch_errors_total` | counter | `resource` = `queries`, `transactions`, `locks` | Failed fetches. |
| `tuskd_snapshot_resources` | gauge | `resource` | Rows in the last successful fetch (kept as-is while a fetch is failing). |
| `tuskd_violations_detected_total` | counter | `rule`, `resource` | Violations detected. |
| `tuskd_violations_active` | gauge | `rule` | Violations currently open. |
| `tuskd_actions_total` | counter | `rule`, `action`, `result` = `executed`, `failed`, `dry_run`, `blocked_audit` | Actions taken. `dry_run` counts firings suppressed by `dry_run: true`; actions triggered manually from the TUI count as `executed` or `failed`. `blocked_audit` (only with `--audit-required`) counts each attempt refused because its intent could not be recorded. Firings suppressed by `cooldown` are not counted. |
| `tuskd_rules` | gauge | `state` = `enabled`, `disabled` | Rules in the running config. |
| `tuskd_config_reloads_total` | counter | `result` = `success`, `failure` | `SIGHUP` reloads of rules, notifiers and `protect:` / action caps. |
| `tuskd_config_last_reload_success_timestamp_seconds` | gauge | | Last successful config load (startup counts). |
| `tuskd_audit_write_errors_total` | counter | | Failed audit writes and fsyncs; each failed write is a lost audit event. |
| `tuskd_audit_healthy` | gauge | | 1 while the last audit write and fsync succeeded, 0 while the audit log is failing (or its reopen failed). |
| `tuskd_notifications_total` | counter | `notifier`, `result` = `delivered`, `failed`, `dropped`, `suppressed` | Notifications by outcome (see [Notifications](#notifications)). `failed` means every attempt failed. |
| `tuskd_notification_queue_length` | gauge | `notifier` | Notifications waiting for delivery. |

Labels are limited to rule names and fixed values, never PIDs, users or SQL. After a reload that
removes a rule, its per-rule series stay exported until `tuskd` restarts, so counters never
disappear mid-window and `tuskd_violations_active` can still fall to zero as its violations close.

Example Prometheus scrape config:

```yaml
scrape_configs:
  - job_name: tuskd
    static_configs:
      - targets: ["db-monitor.internal:9187"]
```

Example alerts:

```yaml
groups:
  - name: tuskd
    rules:
      - alert: TuskdBlind
        expr: time() - tuskd_last_successful_evaluation_timestamp_seconds > 60
        for: 1m
        annotations:
          summary: tuskd has not completed a full evaluation for over a minute
      - alert: TuskdActionFailures
        expr: increase(tuskd_actions_total{result="failed"}[5m]) > 0
        annotations:
          summary: tuskd failed to cancel or terminate a backend
```

**systemd:** the `.deb`/`.rpm` packages install `tuskd.service` and create a `tusk`
system user, but do not enable or start anything. The unit runs `tuskd -P production`
as `tusk` with `HOME=/var/lib/tusk`, so the daemon reads
`/var/lib/tusk/.config/tusk/config.yaml` (not your own `~/.config`):
```bash
sudo install -d -o tusk -g tusk -m 0700 /var/lib/tusk/.config/tusk
sudo install -o tusk -g tusk -m 0600 ~/.config/tusk/config.yaml /var/lib/tusk/.config/tusk/
sudo systemctl edit tuskd            # override ExecStart to change the profile
sudo systemctl enable --now tuskd
```
The unit file is at [`packaging/tuskd.service`](packaging/tuskd.service) if you install
from a tarball instead.

### Notifications

`tuskd` can post violation events to a generic JSON webhook or a Slack-compatible incoming webhook.
Notifications observe enforcement: a rule keeps its single `action`, and an optional `notify` list names
profile-level `notifiers` that are told what happened. Delivery runs on background workers and never
blocks or alters evaluation.

```yaml
profiles:
  production:
    notifiers:
      oncall:
        type: slack                      # Slack-compatible incoming webhook payload
        url_env: TUSK_SLACK_WEBHOOK      # read the URL from this environment variable (preferred)
        on: [sent, error]                # default
      events:
        type: webhook                    # generic JSON POST
        url: https://example.internal/tusk
        headers: { Authorization: "Bearer ${TUSK_WEBHOOK_TOKEN}" }   # ${VAR} expanded from the environment
        on: [dry_run, closed]
        timeout: 5s
    rules:
      - name: kill-idle-in-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        notify: [oncall, events]
```

| Notifier field | Meaning |
|---|---|
| `type` | `webhook` or `slack`. |
| `url` / `url_env` | Exactly one. The endpoint, or the name of an environment variable holding it. Must be `https`, except for `localhost`/loopback hosts or when `allow_insecure: true`. |
| `on` | Events to deliver; default `[sent, error]`. See below. |
| `headers` | Extra request headers. `${VAR}` is expanded from the environment at load; an unset variable is an error. |
| `timeout` | Per-attempt HTTP timeout; default `5s`, at most `1m`. |
| `min_interval` | Minimum time between `detected`, `closed` and `dry_run` notifications from this notifier; default `0` (off). Excess ones are suppressed. It never applies to `sent` and `error`, so the outcome of an action is always reported (those are already bounded by rule cooldowns). |
| `dedupe` | Window in which a repeat of the same (rule, violation, event) is suppressed; a new violation on the same backend is not a repeat; default `60s`, `0` disables. This keeps a rule with `cooldown: 0` from posting on every tick. |
| `allow_insecure` | Permit plain `http` to a non-loopback host. |

Events: `detected` (violation opened), `sent` (action executed), `error` (action failed), `closed`
(violation ended), and `dry_run` (what a `dry_run` rule would have done: its action event, which is
otherwise never delivered). Manual actions run from the TUI on a dry-run rule really execute, so they are
reported as `sent` or `error`.

The generic webhook body is one JSON object: the [audit log](#daemon) fields of the event plus
`schema` (currently `1`), `profile` and `tuskd` (the daemon version).

```json
{"schema":1,"profile":"production","tuskd":"v0.2.0","time":"2026-01-02T03:04:05.123456789Z","seq":12,"violation_id":3,"kind":"sent","message":"executed terminate on PID 4242","rule":"kill-idle-in-txn","resource":"transaction","pid":4242,"action":"terminate","dry_run":false,"user":"app","app":"billing","database":"prod","client_addr":"10.0.0.7","state":"idle in transaction","query":"SELECT 1"}
```

The Slack body is `{"text": "..."}`, a one-line summary (rule, action and result, pid, user, application,
database, and the query truncated to 200 characters). `&`, `<` and `>` are escaped in query text and
application names, so a query cannot inject mentions or links.

**Delivery semantics.**
- Each notifier has an in-memory queue of 256 messages and one worker. If the queue is full the oldest
  message is dropped (counted as `dropped`).
- A request is retried up to 3 attempts in total on network errors, `5xx` and `429` with exponential backoff
  and jitter; `Retry-After` is honored up to 30s. Other `4xx` responses are not retried. Redirects are never
  followed.
- Delivery is at-most-once after retries and is not durable: a restart loses whatever is queued. On
  shutdown `tuskd` flushes queues for up to 5s, then drops the rest and logs how many. The audit log is the
  durable record of what happened.
- On `SIGHUP` notifiers are re-read (including `url_env` values) and swapped together with the rules; if the
  new definitions are invalid the previous rules and notifiers stay in place. A removed notifier flushes its
  queue (up to the same 5s) and then stops; messages already queued for an event that is no longer in a kept
  notifier's `on:` list are not delivered. Events of a violation whose rule was removed are no longer notified.

**Destinations.** URLs are operator-configured, so `https` to any host is allowed: there is no filtering of
private, link-local or metadata addresses. Plain `http` is limited to loopback unless `allow_insecure` is set.
Redirects are never followed.

**Secrets.** Webhook URLs are credentials. Prefer `url_env` (or `${VAR}` in `headers`) over writing them into
the config file, and keep the file `0600`. `tuskd` never logs URLs, headers or their values, only the
notifier's name. A notifier is validated at startup (an error stops `tuskd`) and on reload.

**The TUI** (`tusk`) loads configs containing `notifiers:` and `notify:` and preserves them when its rule
editor or setup screen saves the file, but it does not deliver notifications. Only `tuskd` does.

### Reloading config and log rotation

Send `SIGHUP` (`systemctl reload tuskd`, or `kill -HUP <pid>`) to:

- **Reload rules.** `tuskd` re-reads the config file, re-resolves the profile it was started with, and
  swaps in the recompiled rules (honoring `readonly`) and [notifiers](#notifications). It logs one line with the rule counts before and
  after and the names of rules added, removed and changed.
- **Apply `protect:` and the action caps.** The `protect:` block (`users`, `apps`, `superusers`, `replication`) and
  `max_actions_per_tick` / `max_actions_per_minute` are swapped in together with the rules, so a tick never runs
  new rules under old limits. Tightening and loosening both apply. Actions already taken in the current minute
  still count against the new per-minute cap; a reload does not reset the budget. When they changed, `tuskd`
  logs which fields (names only, never the protected users or app patterns). A reload waits for the
  evaluation tick in progress, which can be slow, and that tick finishes under the **old** rules and limits;
  `tuskd` logs `waiting for the current evaluation tick to finish` and how long it waited.
- **Reopen the audit file**, so `logrotate` can rotate it by renaming. Stdout auditing is unaffected.

If the config can't be loaded, the profile is missing, a rule fails to compile, a notifier is invalid, `protect:` or a cap is invalid, or the profile now has no
rules, `tuskd` logs the reason at error level, counts a failed reload, and keeps running the previous rules and safety limits. Violations already
recorded for a removed rule stay in the history until they expire.

Connection settings (`url`, `host`, `port`, `user`, `password`, `database`, `sslmode`, `connect`) are
**not** reloaded: if they changed, `tuskd` logs a warning (without the values) that a restart is
required, and still applies the rule changes. `readonly` is likewise fixed at startup: if it changed,
`tuskd` logs a warning that a restart is required (the rules are recompiled with the new value, but the engine and
database keep the startup setting). Command-line flags such as `--interval` also need a restart.

```
/var/log/tuskd/audit.jsonl {
    weekly
    rotate 8
    compress
    delaycompress
    missingok
    postrotate
        systemctl reload tuskd.service
    endscript
}
```

## Container

A multi-arch (`linux/amd64`, `linux/arm64`) image of `tuskd` is published to
`ghcr.io/fraser-isbester/tuskd` on each release, tagged `<version>`, `<major>.<minor>`
and `latest` (the floating tags are not moved for prereleases). It is a static binary on
`distroless/static`, runs as a non-root user (UID 65532), and reads its config from
`/etc/tusk/config.yaml` (`TUSK_CONFIG`).

```bash
docker run --rm \
  -v "$PWD/config.yaml:/etc/tusk/config.yaml:ro" \
  ghcr.io/fraser-isbester/tuskd:latest -P production
```

The config holds the database password, so in Kubernetes keep it in a Secret rather
than a ConfigMap; see [`examples/kubernetes/tuskd.yaml`](examples/kubernetes/tuskd.yaml)
for a Deployment (non-root, read-only root filesystem, no Service) that mounts one.

The image supports **direct connections only**. It contains neither `kubectl` nor `ssh`,
so `connect.via: kube-port-forward` and `exec` profiles fail at startup with an error
naming the missing binary. Point `url`/`host` at a database the container can reach, or
run `tuskd` on a host that has the tunnel tooling.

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

### Credentials

Keep passwords out of `config.yaml`. A profile's password comes from the first
of these that applies:

1. `password_command` — an argv (no shell) whose trimmed stdout is the password,
   re-run for every new connection.
2. `password:`, or a password embedded in `url:`.
3. `PGPASSWORD`.
4. `~/.pgpass` (or `$PGPASSFILE`), matched on `host:port:database:user`. It is
   only consulted when nothing above supplied a password.

`password_command` cannot be combined with `password` or a password in `url`;
tusk names the profile in the error and does not connect.

**pgpass.** Omit `password` and tusk connects without one, so pgpass applies.
A profile with `host`/`port` is matched on those, like `psql`. A tunneled
profile connects to `127.0.0.1:<local_port>`, which no pgpass line matches, so
name the entry to use (`pgpass_port` defaults to 5432):

```yaml
profiles:
  prod:                      # ~/.pgpass: db.internal:5432:appdb:readonly:s3cret
    host: db.internal
    user: readonly
    database: appdb
  prod-tunnel:
    connect: {via: kube-port-forward, target: svc/postgres, namespace: databases}
    user: readonly
    database: appdb
    pgpass_host: db.internal
    pgpass_port: 5432
```

**Service file.** `service:` selects an entry in `~/.pg_service.conf`
(`$PGSERVICEFILE`). Fields on the profile override the service; fields it
leaves unset come from the service, so tusk's usual `postgres` user, `postgres`
database and `sslmode: disable` defaults do not apply to a profile with a
`service`. Tunnels still supply host and port. `service` and `url` are mutually
exclusive (a `service=` inside a `url` also works). The password still comes
from the list above, typically pgpass.

```yaml
profiles:
  prod:
    service: prod            # [prod] host=db.internal user=readonly dbname=appdb
    readonly: true
```

**password_command.** For short-lived credentials. The command is re-run for
every new physical connection, so a pool that outlives a token keeps working
(concurrent connections share one run, and after a failure the error is
replayed for about 5 seconds rather than respawning the command). The first
line of stdout is the password; stderr is discarded. It has
`password_command_timeout` (default `10s`), its output is limited to 16 KiB,
and errors only report the program name and exit status (run the command by
hand to see why), never what it printed. The program must be a bare name
(looked up on `PATH`) or an absolute path, not `./helper`.

```yaml
profiles:
  rds:
    host: mydb.abc123.us-east-1.rds.amazonaws.com
    user: iam_monitor
    database: appdb
    sslmode: verify-full     # a token is a bearer secret: verify the server
    password_command:
      - aws
      - rds
      - generate-db-auth-token
      - --hostname=mydb.abc123.us-east-1.rds.amazonaws.com
      - --port=5432
      - --username=iam_monitor
  vault:
    host: db.internal
    user: tusk_monitor
    database: appdb
    sslmode: verify-full     # or: require_auth=scram-sha-256 via a service/url
    password_command: ["vault", "kv", "get", "-field=password", "secret/tusk/db"]
```

> **Security:** `password_command` and `connect.via: exec` run programs named
> in `config.yaml` with your privileges, and the child inherits tusk's
> environment. So `tusk` and `tuskd` refuse to load a config that uses either
> unless the file, and its parent directory, are owned by you or root and not
> writable by group or others. There is no private-group exception: a `0664`
> file is refused. Fix it with `chmod go-w ~/.config/tusk/config.yaml` (the
> error prints the exact command). A sticky parent directory is accepted. The
> check uses the file descriptor tusk reads, is skipped on Windows, and does
> not apply to configs that define neither. Don't point these at a program an
> attacker could replace, and prefer `sslmode: verify-full` (or
> `require_auth=scram-sha-256`) so a fetched token is only ever sent to the
> real server.
>
> **Behavior change:** the same check now applies to existing configs that use
> `connect.via: exec`; a group- or world-writable config that worked before
> is refused until its mode is fixed.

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
| `cooldown` | Minimum interval between action firings per target (backend, plus transaction or query) |
| `dry_run` | Record violations but don't execute the action |
| `notify` | `tuskd` only: names of profile `notifiers` to tell about this rule's events ([Notifications](#notifications)) |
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
logged at startup. `protect.self` cannot be disabled (a profile that tries is rejected when it is used). Managed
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
| `c` | Cancel the selected query, after confirming (queries view, query detail) |
| `t` | Terminate the selected session, after confirming (queries, transactions, locks, details) |
| `y` / `n` / `Esc` | In the confirmation: yes / no / dismiss. `Enter` presses the focused button (No by default) |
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
