---
title: Notifications
description: Send rule events to Slack or a webhook.
---

`tuskd` can send rule events to Slack or a webhook. Define the destinations on the profile, and
list them on each rule that uses them:

```yaml
profiles:
  production:
    notifiers:
      oncall:
        type: slack
        url_env: TUSK_SLACK_WEBHOOK        # the variable that holds the URL
      events:
        type: webhook
        url: https://example.internal/tusk
        headers: { Authorization: "Bearer ${TUSK_WEBHOOK_TOKEN}" }
        on: [dry_run, closed]
    rules:
      - name: kill-idle-in-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        notify: [oncall, events]
```

A webhook URL is a credential, so prefer `url_env` to `url`. tusk never logs URLs or headers. Only
`tuskd` sends notifications; the terminal interface does not. A rule that lists a notifier the profile does
not define is a configuration error.

## Events

| `on` | When |
| --- | --- |
| `sent` | An action was carried out (default) |
| `error` | An action failed (default) |
| `detected` | A violation opened |
| `closed` | A violation ended |
| `dry_run` | A dry-run rule would have acted |

## Settings

| Key | Means | Default |
| --- | --- | --- |
| `type` | `slack` or `webhook` | required |
| `url`, `url_env` | Exactly one: the address, or the variable that holds it | required |
| `on` | Which events to send | `[sent, error]` |
| `headers` | Extra headers. `${VAR}` is read from the environment, and must be set | none |
| `timeout` | Limit for one attempt, at most `1m` | `5s` |
| `min_interval` | Least time between `detected`, `closed` and `dry_run` messages | `0` (no limit) |
| `dedupe` | How long to suppress repeats of one event for one violation. `0` sends them all | `60s` |
| `allow_insecure` | Allow plain `http` to other machines. `http` to localhost is always allowed | `false` |

## Message format

Slack gets one line: the rule, the action and its result, the profile, the session, and the first 200
characters of the query. Query text is escaped, so it cannot mention people or insert links.

A webhook gets a JSON `POST` with the fields of the [audit record](../audit/#records) of the event, plus
`schema` (currently `1`), `profile` and `tuskd` (the daemon's version), all in one object.

## Delivery

Notifications are sent in the background and can be lost. Use the [audit log](../audit/) as the complete record.

- Each message gets up to three attempts, on network errors, `429` and `5xx`. `Retry-After` is
  respected up to 30 seconds. Redirects are not followed.
- Each destination has a queue of 256. When it is full, the oldest message is dropped.
- On shutdown, `tuskd` spends up to 5 seconds sending what is left.

`tuskd_notifications_total` [counts](../metrics/) what was delivered, failed, dropped and suppressed.
