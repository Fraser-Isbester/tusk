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
