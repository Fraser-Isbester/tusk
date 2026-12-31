---
title: Audit log
description: The JSON record of rule events, log rotation and required auditing.
---

`tuskd` writes one JSON object for every event of every violation, dry runs included. It goes to standard
output, or to a file:

```sh
tuskd -P production --audit-file /var/log/tuskd/audit.jsonl
```

## Records

```json
{"time":"2026-12-24T05:20:40.42721261Z","seq":4,"violation_id":1,"kind":"sent","message":"executed terminate on PID 915","rule":"idle-in-transaction-5s","resource":"transaction","pid":915,"action":"terminate","dry_run":false,"user":"app","app":"orders_worker","database":"shop","state":"idle in transaction","query":"update orders set status = 'paid' where id = 1;"}
```

| `kind` | Means |
| --- | --- |
| `detected` | The rule matched |
| `intent` | About to act. Only with `--audit-required` |
| `action` | The action was triggered, or would have been in a dry run |
| `sent` | It was carried out |
| `error` | It failed |
| `skipped` | A [guard](../safety/#guards) blocked it, or the target had ended |
| `cooldown` | The rule will now wait before acting on this target again |
| `closed` | The condition is no longer true |

- `seq` is the true order of events, and `violation_id` ties together those of one violation. Both start again
  at 1 when `tuskd` restarts.
- `dry_run` is `true` when the action was held back.
- `manual` is `true` on the events of an action that was triggered by hand. `dry_run` is then `false`,
  because a manual action runs even on a dry-run rule.
- `client_addr` is the client's address, on query and transaction records.
- Lock records add `blocking_pid`. Empty fields are left out, and `query` is cut at 1,024 characters.

The records contain SQL, with whatever values your application put in it. The file is created readable
only by its owner.

## Log rotation

`tuskd` reopens the file when it receives `SIGHUP`:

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

## Require audit records

By default, `tuskd` keeps enforcing rules when it cannot write the audit log, for example because the disk
is full, and logs that events were lost. With `--audit-required`, `tuskd` writes an `intent` record and waits for it to reach
the disk before it cancels or terminates anything. If that fails, it does not act. The flag needs
`--audit-file`.

[Guards](../safety/#guards) are checked first. An action that a guard blocks at this point gets a `skipped`
record and no `intent`. Guards are checked again when the signal is sent, after the `intent`.

```sh
tuskd -P production --audit-file /var/log/tuskd/audit.jsonl --audit-required
```

While the log is failing:

- `/readyz` answers `503` and `tuskd_audit_healthy` is 0.
- Blocked actions are counted in `tuskd_actions_total` as `blocked_audit`.
- Rules are still evaluated, and notifications still sent.
- `tuskd` tries the file again at least 5 seconds apart, and goes on by itself once a write succeeds.
  After a failed reopen, fix the path and send another `SIGHUP`.

### Matching intents to outcomes

Each `intent` is followed by a `sent`, an `error` or a `skipped` with the same `violation_id`. `skipped`
means that nothing was signalled: the target had ended, its identity could not be verified, or a guard
refused it when the signal was sent. An
`intent` without one of these means that `tuskd` stopped in between. **The action may have happened.** To
find these, match each `intent` with the first later `sent`, `error` or `skipped` by `seq`. An `intent`
followed by another for the same violation, with no outcome between, counts too.

`intent` records also carry `backend_start`, and `xact_start` for transactions, to tell apart two sessions
that had the same process ID.

"On disk" means that the local file system confirmed it. Nothing is replicated.
