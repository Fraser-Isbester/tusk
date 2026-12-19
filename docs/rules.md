# Rules Engine & Safety Guards

Tusk includes a [CEL](https://cel.dev/)-based rules engine that evaluates policies against live query, transaction, and lock state in both `tusk` and the headless `tuskd` daemon.

## Rule fields

| Field | Description |
|-------|-------------|
| `resource` | `query`, `transaction`, or `lock` |
| `when` | CEL expression evaluated against the resource fields |
| `action` | `terminate`, `cancel`, or `log` |
| `cooldown` | Minimum interval between action firings per target (backend, plus transaction or query) |
| `dry_run` | Record violations but don't execute the action |
| `notify` | `tuskd` only: names of profile `notifiers` to tell about this rule's events ([Notifications](daemon.md#notifications)) |
| `readonly` | Profile-level: no cancel or terminate by any path ([Read-only profiles](configuration.md#read-only-profiles)) |
| `confirm_kills` | Profile-level: `false` skips the confirmation for `c` and `t` (default `true`, see [Cancel and terminate from the UI](tui.md#cancel-and-terminate-from-the-ui)) |

Actions are verified against the backend's `backend_start` (and the transaction or query's start) before signaling, so the connecting role needs `pg_read_all_stats` (or `pg_monitor`) to see those for other users' sessions, plus `pg_signal_backend` (or superuser) to signal them. Without it, actions are skipped and logged rather than sent.

## CEL expression fields

- **Query**: `pid`, `user`, `app`, `database`, `state`, `backend_type`, `duration`, `wait_event_type`, `wait_event`, `query`, `blocked_by`, `query_id`, `route`, `controller`, `action_name`, `framework`
- **Transaction**: `pid`, `user`, `app`, `database`, `state`, `backend_type`, `xact_duration`, `query_duration`, `query`, `lock_count`
- **Lock**: `blocked_pid`, `blocking_pid`, `blocked_user`, `blocking_user`, `blocked_app`, `blocking_app`, `blocked_backend_type`, `blocking_backend_type`, `lock_type`, `mode`, `wait_duration`

## Safety limits

A loose rule must not be able to take down the database, so `cancel` and `terminate` are fenced in by guards that run in the engine just before an action executes, for automatic and manual (Activity pane) actions alike. They never apply to the `log` action. A guarded action is not executed: the violation is still recorded, with an `action skipped` event that names the guard (`action skipped: blocked by guard <name>: <why>`).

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

**Defaults apply when the block is absent.** Existing configs whose rules target sessions of superusers or replication roles stop acting on them after upgrading; set `protect: {superusers: false}` to restore the old behavior. The active protections are logged at startup. `protect.self` cannot be disabled (the config is rejected). Managed services' admin roles (`rds_superuser`, `cloudsqlsuperuser`) are not `rolsuper`: list the roles that carry them under `users:`. Role attributes are read from `pg_roles` and refreshed about once a minute; if they cannot be read, cancel and terminate are skipped.

**Caps.** At most `max_actions_per_tick` (per 2s evaluation) and `max_actions_per_minute` (sliding window) cancel/terminate actions run across all rules. Over the cap, the least recently attempted violations go first (so ones a cancel does not end cannot starve the rest); the rest get an `action skipped` event and a single warning is logged per tick. They keep their cooldown free and are retried on later ticks. Manual actions are not capped, but are refused on protected sessions (there is no way to override a guard from the UI), and `c`/`t` in the views are refused the same way.

Client backend, superuser and replication checks are repeated inside the signal statement itself, so a role altered since its attributes were last read is still not signaled; actions that signal nothing (target gone, guard refused) do not count against the caps.

**Dry-run.** Guards do not skip dry-run actions, since nothing runs; instead the violation gets `dry-run: would be blocked by guard <name>: <why>`, so you can see a rule's effect before arming it.

For a `lock` rule the action targets the blocked backend, so the guards check the blocked side (`blocked_backend_type`, `blocked_user`, `blocked_app`).

## Rules quick start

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

### Validating rules offline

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

### Testing rules against the live database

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

### Starter rules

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
