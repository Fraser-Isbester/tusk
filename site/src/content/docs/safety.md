---
title: Safety
description: Confirmation, guards and rate limits for cancel and terminate.
---

`cancel` stops a query and leaves its session connected. `terminate` ends the session, and rolls back
whatever transaction it had open.

## Confirmation

![The confirmation before terminating a session](../../assets/terminate.png)

`c` and `t` ask first, and **No** is selected, so `Enter` alone does nothing. Press `y` to
confirm.

PostgreSQL reuses process IDs, so tusk records when the session,
and its query or transaction, started. The server checks this in the same statement that sends the
signal. If the session has moved on while you were reading, nothing is sent and tusk says so.

If the role cannot see when a session started, tusk refuses to signal it. Grant `pg_read_all_stats` or
`pg_monitor`.

On the locks view, `t` terminates the session **holding** the lock. `confirm_kills: false` on a profile
skips the question, but none of the checks.

## Guards

Guards apply to both keys and rules. A blocked action is reported with the name of the guard.

| Guard | Protects | Change it |
| --- | --- | --- |
| `backend_type` | Anything that is not a client: autovacuum, replication, background workers | never |
| `protect.self` | tusk's own connections | never |
| `protect.superusers` | Superusers' sessions | `superusers: false` |
| `protect.replication` | Sessions of roles that can replicate | `replication: false` |
| `protect.users` | Roles you list | `users: [...]` |
| `protect.apps` | Applications you list. `*` matches anything | `apps: [...]` |
| `role_lookup` | Every session whose role tusk could not check | never |

```yaml
profiles:
  production:
    protect:
      users: [rds_admin]
      apps: ["pg_dump", "pgbackrest*"]
    max_actions_per_tick: 5       # default 5, 0 for no limit
    max_actions_per_minute: 30    # default 30, 0 for no limit
```

The administrators of hosted services, such as members of `rds_superuser` and `cloudsqlsuperuser`, are not PostgreSQL
superusers. List them under `users`.

## Rate limits and dry run

The two caps above cover all rules together, so a rule that matches too much has a limited effect. Actions over
the cap are recorded and retried later. Actions you take by hand are not counted.

A `dry_run` rule never acts automatically. If a guard would have blocked the action, the violation says so.

A [read-only profile](../connect/#read-only) refuses every cancel and terminate, whatever the rules say.
