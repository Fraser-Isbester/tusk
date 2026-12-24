---
title: Rules
description: Describe a problem once, watch what it would match, then let tusk handle it.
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
| `dry_run` | Record what would happen, and do nothing |
| `enabled` | `false` turns the rule off |
| `notify` | Whom [`tuskd` tells](../notifications/) |

For a `lock` rule, the target is the session that is **waiting**, so `log` is nearly always the right
action.

## From nothing to enforcing

**1. Start with the starter pack.** Six rules for the usual problems, all in dry-run. This adds them to a profile that has no rules yet:

```sh
tusk rules init -P dev
```

**2. See what they match now.** This reads the live database and cannot act:

```sh
tusk rules test -P dev
tusk rules test -P dev --watch 30s
```

**3. Leave them running.** Start `tusk -P dev`, or [`tuskd`](../daemon/) to have it always on. After a
few days, look at `:violations`.

**4. Arm the ones you trust.** Delete `dry_run: true` from a rule. The [safety
limits](../safety/#limits-on-every-action) still apply.

You can also write rules inside tusk: press `n` in `:rules`. The form shows what the expression
matches as you type. It saves to the configuration file and keeps your comments.

## Check rules in CI

```sh
tusk rules validate --all --strict
```

This compiles every rule and reports unknown fields, type errors, bad cooldowns and duplicate names.
It needs no database. `--strict` also fails on warnings, such as a live `terminate` rule without a
cooldown. `--format json` prints the findings as [one document](../rule-reference/#validate).

## When one matches

A match opens a **violation**, which stays open until the condition stops being true. Its history
shows when it was found, what was done, and why something was skipped. Open one from `:violations`,
or see it in the activity pane of any query or transaction. `Enter` on it there fires the rule's action
by hand, after asking. That works for a dry-run rule too, and it really acts.
