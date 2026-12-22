# Configuration & Connections

Tusk reads `~/.config/tusk/config.yaml` (override with `--config <path>` or `$TUSK_CONFIG`; both `tusk` and `tuskd` accept `--config`).

The file is read strictly: an unknown key is a load error that names the key, its line, and the profile (with a "did you mean" hint), so a typo such as `read_only: true` cannot silently leave a profile writable.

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

## Required privileges & `tusk doctor`

tusk works with any role that can connect, but without extra privileges PostgreSQL hides data from it: for other users' sessions `pg_stat_activity` returns NULL query text, state and timestamps unless the role has `pg_read_all_stats`, and `pg_cancel_backend` / `pg_terminate_backend` fail unless the role has `pg_signal_backend`. A minimal-privilege monitoring role:

```sql
CREATE ROLE tusk LOGIN;
GRANT pg_monitor TO tusk;          -- includes pg_read_all_stats
GRANT pg_signal_backend TO tusk;   -- only needed to cancel/terminate sessions
```

`pg_signal_backend` cannot signal sessions owned by superusers; only a superuser can. Omit the second grant for a strictly read-only role (rules with `cancel`/`terminate` actions then fail; use `log` actions or dry-run). `pg_stat_statements` additionally needs `shared_preload_libraries` and `CREATE EXTENSION pg_stat_statements;` in the database you connect to.

Check what a connection can do with:

```bash
tusk doctor -P production          # or: tusk doctor 'postgres://...'
tusk doctor --format json ...      # machine-readable
```

It prints a pass/fail line per feature with the exact `GRANT` that fixes it. Exit status is `0` when fully capable, `1` when degraded, `2` when it cannot connect. The TUI shows a one-time notice on startup when the role is limited, and `tuskd` logs a warning (and names any enabled cancel/terminate rules that cannot work) at startup. Neither refuses to run.

Hosted PostgreSQL services often restrict superuser access and how roles are granted; check your provider's documentation for how to grant these roles.

## Credentials

Keep passwords out of `config.yaml`. A profile's password comes from the first of these that applies:

1. `password_command` — an argv (no shell) whose trimmed stdout is the password, re-run for every new connection.
2. `password:`, or a password embedded in `url:`.
3. `PGPASSWORD`.
4. `~/.pgpass` (or `$PGPASSFILE`), matched on `host:port:database:user`. It is only consulted when nothing above supplied a password.

`password_command` cannot be combined with `password` or a password in `url`; tusk names the profile in the error and does not connect.

### pgpass

Omit `password` and tusk connects without one, so pgpass applies. A profile with `host`/`port` is matched on those, like `psql`. A tunneled profile connects to `127.0.0.1:<local_port>`, which no pgpass line matches, so name the entry to use (`pgpass_port` defaults to 5432):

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

### Service file

`service:` selects an entry in `~/.pg_service.conf` (`$PGSERVICEFILE`). Fields on the profile override the service; fields it leaves unset come from the service, so tusk's usual `postgres` user, `postgres` database and `sslmode: disable` defaults do not apply to a profile with a `service`. Tunnels still supply host and port. `service` and `url` are mutually exclusive (a `service=` inside a `url` also works). The password still comes from the list above, typically pgpass.

```yaml
profiles:
  prod:
    service: prod            # [prod] host=db.internal user=readonly dbname=appdb
    readonly: true
```

### `password_command`

For short-lived credentials. The command is re-run for every new physical connection, so a pool that outlives a token keeps working (concurrent connections share one run, and after a failure the error is replayed for about 5 seconds rather than respawning the command). The first line of stdout is the password; stderr is discarded. It has `password_command_timeout` (default `10s`), its output is limited to 16 KiB, and errors only report the program name and exit status (run the command by hand to see why), never what it printed. The program must be a bare name (looked up on `PATH`) or an absolute path, not `./helper`.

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

> **Security:** `password_command` and `connect.via: exec` run programs named in `config.yaml` with your privileges, and the child inherits tusk's environment. So `tusk` and `tuskd` refuse to load a config that uses either unless the file, and its parent directory, are owned by you or root and not writable by group or others. There is no private-group exception: a `0664` file is refused. Fix it with `chmod go-w ~/.config/tusk/config.yaml` (the error prints the exact command). A sticky parent directory is accepted. The check uses the file descriptor tusk reads, is skipped on Windows, and does not apply to configs that define neither. Don't point these at a program an attacker could replace, and prefer `sslmode: verify-full` (or `require_auth=scram-sha-256`) so a fetched token is only ever sent to the real server.

## Profile display settings

| Field | Description |
|-------|-------------|
| `refresh_interval` | How often activity views, the header and the rules engine poll. Go duration, default `2s`, minimum `500ms` (tusk refuses to start with a lower value and names the profile). Slower views (tables and indexes every 30s, slow statements and roles every 10s, databases and replication every 5s, maintenance every 10s) keep their own cadence but never poll faster than this. Overridden by `--refresh`. |
| `color` | A color name (`red`, `darkorange`, ...) or `#RRGGBB`. Draws the profile name in the header and the status-bar view pill in that color, so a production profile is visually distinct. An invalid value is reported once at startup and the default colors are used. |
| `explain` | Profile-level or top level (a profile overrides the top level): `on` (default) or `off`. `off` removes `e`'s EXPLAIN and its hint. See [EXPLAIN](tui.md#explain). An unknown value is refused at startup and names the profile. |
| `clipboard` | Profile-level or top level (a profile overrides the top level): `auto` (default), `osc52`, `native` or `off`. See [Copying to the clipboard](tui.md#copying-to-the-clipboard). An unknown value is refused at startup and names the profile. |

## Read-only profiles

`readonly: true` on a profile (or `--readonly` on `tusk` or `tuskd`, for any profile or an ad-hoc connection string) means tusk never cancels a query or terminates a backend through that connection, by any path:

- the `c` and `t` keys in the list and detail views show "profile is read-only" instead of opening a confirmation, and their hints are dimmed;
- rule actions `cancel` and `terminate` are forced to `dry_run`: violations are recorded and annotated, nothing is sent;
- firing a `cancel` or `terminate` action by hand from the Activity pane is refused, and the refusal is logged on the violation as `blocked by guard readonly`;
- the database layer itself refuses to send the signal functions (`db.ErrReadOnly`), so a code path that forgot to check is still blocked;
- the header shows a `READONLY` badge, and `tuskd` logs at startup that the profile is readonly and every action is a dry-run.

Still allowed: everything that reads (all views, violations, the dry-run annotations) and `log` actions, which only write a log line, including when fired manually.

What it does not do: it is a check inside tusk, not a database privilege restriction. It does not stop another client using the same credentials, and it does not rely on `default_transaction_read_only` or session settings, which do not block `pg_cancel_backend` / `pg_terminate_backend`. Inside tusk the check is structural (every signal goes through one guarded function, and a test enforces that on the source), but it covers tusk's own code only. For a hard guarantee, also connect as a role that is not a superuser and has not been granted `pg_signal_backend`, so the server refuses the signal whatever tusk does. (Seeing other users' session details still needs `pg_read_all_stats` or `pg_monitor`, which do not allow signaling.)

## Connecting to remote / VPC databases

Production and staging databases usually aren't reachable directly — they live inside a VPC. A profile's `connect:` block tells tusk how to reach them, and tusk establishes the tunnel itself (and tears it down on exit). This works for both `tusk` and the `tuskd` daemon.

**Kubernetes port-forward** (e.g. Postgres in a GKE cluster) — tusk runs `kubectl port-forward` for you:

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

**Arbitrary tunnel command** (`exec`) — the escape hatch for SSH bastions, the Cloud SQL Auth Proxy, or anything else. `{local_port}` is substituted with an auto-picked free port that tusk then connects to:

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

For tunnel methods, credentials and the database name come from the profile fields (`user`/`password`/`database`/`sslmode`); host and port are supplied by the tunnel. The default method is `direct`, which uses `url`/fields as-is. `kubectl` / `cloud-sql-proxy` / `ssh` must be on your `PATH`.
