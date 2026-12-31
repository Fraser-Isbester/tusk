---
title: Explain
description: Query plans, unsupported statements and the security risk of planning.
---

`e` on a query, a transaction or a slow statement shows the plan PostgreSQL would use for it. This is
always plain `EXPLAIN`, never `EXPLAIN ANALYZE`. The statement is planned and not run, so there are no
real timings.

The plan is made with **tusk's** role and `search_path`, which the footer shows. The application may get
a different one.

## Unsupported statements

tusk does not explain a statement when:

- **The text is incomplete.** The server cuts long statements at `track_activity_query_size`.
- **It has placeholders** such as `$1` and the server is older than PostgreSQL 16. From 16 on you
  get the generic plan.
- **It ran in another database.** Switch with `:db`.
- **It is more than one statement**, or one that cannot be explained. tusk plans `SELECT`, `INSERT`,
  `UPDATE`, `DELETE`, `MERGE`, `VALUES` and `TABLE` statements.
- **The server hides the text.** tusk's role needs `pg_read_all_stats` or `pg_monitor` to see the
  statements of other users.

## Security

:::danger
Planning a statement can run functions, including ones that are not in its text.
:::

PostgreSQL evaluates functions marked `IMMUTABLE` while it plans. They can be attached to a table through
an index, a default, a constraint, a view or a row security policy. So explaining a plain
`SELECT * FROM orders` can run a function that somebody attached to `orders`, with tusk's
privileges. If tusk's role is a superuser, that includes running programs on the database server.

If you do not control the schema, connect as an ordinary role, or turn the key off:

```yaml
profiles:
  untrusted:
    explain: off
```

Set `explain: off` at the top level of the file to make it the default for every profile.

`readonly` does not change any of this.

### Mitigations

- **Privileged roles must confirm every time.** This covers superusers and members of
  `pg_execute_server_program` or `pg_write_server_files`, and any role tusk could not check. Cancel is
  selected.
- **The statement itself cannot run.** tusk refuses multiple statements before contacting the server,
  uses a fixed list of options, sends the text through a protocol that accepts only one command, and
  plans inside a read-only transaction that it rolls back.
- **It gives up quickly**: after 5 seconds, or 2 waiting for a lock.
- **The connection is closed afterwards**, so session state does not affect later queries.

These reduce the risk but do not prevent a malicious function from running.
