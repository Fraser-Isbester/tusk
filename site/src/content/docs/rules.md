---
title: Rules
description: Log, cancel or terminate queries, transactions and lock waits that match a condition.
---

A rule is a condition and an action. It is checked against every query, transaction or lock wait each
time tusk polls, every 2 seconds by default.

```yaml
profiles:
  dev:
    url: postgres://postgres@localhost:5432/mydb
    rules:
      - name: kill-idle-in-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        dry_run: true
```

| Field | Means |
| --- | --- |
| `name` | What to call it |
| `resource` | `query`, `transaction` or `lock` |
| `when` | A [CEL](https://cel.dev) expression. [All fields](../rule-reference/) |
| `action` | `log`, `cancel` the query, or `terminate` the session |
| `cooldown` | How long to wait before acting on the same target again |
| `dry_run` | Record the match without acting |
| `enabled` | `false` turns the rule off |
| `notify` | Whom [`tuskd` tells](../notifications/) |

For a `lock` rule, the target is the session that is **waiting**, so `log` is usually the right
action.

## Set up rules

**1. Add the starter rules.** These are six rules for common problems, all in dry-run mode. The profile must not have rules yet:

```sh
tusk rules init -P dev
```

**2. Test them.** This reads the live database and never acts:

```sh
tusk rules test -P dev
tusk rules test -P dev --watch 30s
```

**3. Run them in dry-run mode.** Start `tusk -P dev`, or [`tuskd`](../daemon/) to run continuously. After a
few days, review `:violations`.

**4. Enable actions.** Delete `dry_run: true` from a rule. The
[guards](../safety/#guards) still apply.

You can also write rules in tusk: press `n` in `:rules`. The form shows what the expression
matches as you type. It saves to the configuration file and keeps your comments.

## Check rules in CI

```sh
tusk rules validate --all --strict
```

This compiles every rule and reports unknown fields, type errors, bad cooldowns and duplicate names.
It needs no database. `--strict` also fails on warnings, such as a live `terminate` rule without a
cooldown. `--format json` prints the findings as [one document](../rule-reference/#validate).

## Violations

A match opens a **violation**, which stays open until the condition stops being true. Its history
shows when it was found, what was done, and why something was skipped. Open one from `:violations`,
or see it in the activity pane of any query or transaction. `Enter` on it there fires the rule's action
by hand. `cancel` and `terminate` ask first, as the `c` and `t` keys do. This also runs the action of a dry-run rule. The
[guards](../safety/#guards) are checked before anything is sent, and the rate limits do not apply. A
[read-only profile](../connect/#read-only) refuses it.
