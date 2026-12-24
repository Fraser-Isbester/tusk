---
title: Explain
description: What e shows, when it refuses, and the one risk to know about.
---

`e` on a query, a transaction or a slow statement shows the plan PostgreSQL would use for it. This is
always plain `EXPLAIN`, never `EXPLAIN ANALYZE`. The statement is planned and not run, so there are no
real timings.

The plan is made with **tusk's** role and `search_path`, which the footer shows. The application may get
a different one.

## When it refuses

- **The text is incomplete.** The server cuts long statements at `track_activity_query_size`.
- **It has placeholders** such as `$1` and the server is older than PostgreSQL 16. From 16 on you
  get the generic plan.
- **It ran in another database.** Switch with `:db`.
- **It is more than one statement**, or one that cannot be explained.

## It can run code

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

`readonly` does not change any of this.

## What tusk does about it

- **A powerful role must confirm every time.** This covers superusers and members of
  `pg_execute_server_program` or `pg_write_server_files`, and any role tusk could not check. Cancel is
  selected.
- **The statement itself cannot run.** tusk refuses multiple statements before contacting the server,
  uses a fixed list of options, sends the text through a protocol that accepts only one command, and
  plans inside a read-only transaction that it rolls back.
- **It gives up quickly**: after 5 seconds, or 2 waiting for a lock.
- **The connection is thrown away afterwards**, so nothing left in the session reaches later queries.

These limit the damage. They cannot make a hostile function harmless.
