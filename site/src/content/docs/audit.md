---
title: Audit log
description: The record of everything tuskd did, and how to make it a precondition.
---

`tuskd` writes one JSON object for every event of every violation, dry runs included. It goes to standard
output, or to a file:

```sh
tuskd -P production --audit-file /var/log/tuskd/audit.jsonl
```

## Records

```json
{"time":"2026-01-02T03:04:05.123456789Z","seq":12,"violation_id":3,"kind":"sent","message":"executed terminate on PID 4242","rule":"kill-idle-in-txn","resource":"transaction","pid":4242,"action":"terminate","dry_run":false,"user":"app","app":"billing","database":"prod","client_addr":"10.0.0.7","state":"idle in transaction","query":"SELECT 1"}
```

| `kind` | Means |
| --- | --- |
| `detected` | The rule matched |
| `intent` | About to act. Only with `--audit-required` |
| `action` | The action was triggered, or would have been in a dry run |
| `sent` | It was carried out |
| `error` | It failed |
| `skipped` | A [guard](../safety/#limits-on-every-action), or the target having gone, stopped it |
| `cooldown` | The rule will now wait before acting on this target again |
| `closed` | The condition is no longer true |

- `seq` is the true order of events, and `violation_id` ties together those of one violation. Both start again
  at 1 when `tuskd` restarts.
- `dry_run` is `true` when the action was held back.
- Lock records add `blocking_pid`. Empty fields are left out, and `query` is cut at 1,024 characters.

The records contain SQL, with whatever values your application put in it. The file is created readable
only by its owner.

## Rotate it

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

## No record, no action

Normally a full disk does not stop `tuskd`: it keeps enforcing, and logs that events were lost. With
`--audit-required` it is the other way round. `tuskd` writes an `intent` record and waits for it to reach
the disk before it cancels or terminates anything. If that fails, it does not act.

```sh
tuskd -P production --audit-file /var/log/tuskd/audit.jsonl --audit-required
```

While the log is failing:

- `/readyz` answers `503` and `tuskd_audit_healthy` is 0.
- Blocked actions are counted in `tuskd_actions_total` as `blocked_audit`.
- Rules are still evaluated, and notifications still sent.
- `tuskd` tries the file again at least 5 seconds apart, and goes on by itself once a write succeeds.
  After a failed reopen, fix the path and send another `SIGHUP`.

### Reading the intents

Each `intent` is followed by a `sent` or an `error` with the same `violation_id`. An `intent` without
one means that `tuskd` stopped in between. **The action may have happened.** To find these, match each
`intent` with the first later `sent` or `error` by `seq`. An `intent` followed by another for the same violation, with no outcome between, counts too.

`intent` records also carry `backend_start`, and `xact_start` for transactions, to tell apart two sessions
that had the same process ID.

"On disk" means that the local file system confirmed it. Nothing is replicated.
