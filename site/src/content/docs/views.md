---
title: Views in detail
description: The blocking, replication, maintenance and slow statement views.
---

## Blocking

![The blocking tree](../../assets/blocking.png)

`:blocking` shows which sessions block others. Each session at the top of a tree holds a lock that
others are waiting for, and is not waiting itself. The sessions it blocks are below it. Trees are sorted
by the number of blocked sessions.

- `IDLE IN TXN` marks a blocker with an open transaction that is not running a query.
- A session blocked by several others appears under each, dimmed after the first.
- `CYCLE` marks sessions that wait for each other. This is a deadlock, which PostgreSQL resolves itself.
- `prepared xact` is a prepared transaction. It holds locks but has no session to terminate. Look in
  `pg_prepared_xacts`.

This view has no actions. `Enter` on a session at the top of a tree opens its transaction, or its query
when it has none. `Enter` on a waiting session opens the lock it waits for. On a query page,
`c` cancels and `t` terminates. On a transaction page, `t` terminates. On a lock page, `t` terminates the
blocker. The `/` filter keeps the blockers above whatever it matches.

## Replication

On a **primary**, `:replication` lists each standby and how far behind it is, in bytes and in time.
Below are the replication slots, sorted by how much WAL each forces the server to keep.

An **inactive slot that retains WAL** is highlighted, in red from 1 GiB. The server
keeps that WAL until the slot is read or dropped, which can fill the disk. `unreserved` and `lost` slots
are red too.

On a **standby** it shows the receiver, WAL received against WAL replayed, and the replay delay. That
delay is the age of the last replayed commit, so it also grows when the primary is idle. tusk
adds `(idle?)` when everything received has been replayed and that commit is at least 10 seconds old.
`PAUSED` means that replay is paused on the standby.

`hidden` means that the role may not see other roles' standbys. Grant it `pg_monitor`.

## Maintenance

![The maintenance view](../../assets/maintenance.png)

`:maintenance` shows vacuum progress, transaction ID age and what is preventing cleanup.

- **Running maintenance**: progress of `VACUUM`, `ANALYZE`, `CREATE INDEX` and `CLUSTER`. An autovacuum
  running to prevent wraparound is red.
- **Database XID age**: how close each database is to a forced vacuum, and to the 2^31 limit where the
  server stops accepting writes.
- **Oldest xmin holders**: what prevents dead rows from being removed. Usually a long-open transaction, a
  prepared transaction, a slot, or a standby's feedback. Vacuum can continue once the oldest one ends.
- **Tables**: transaction ID age is yellow at 50% and red at 80% of the table's
  `autovacuum_freeze_max_age` or of the 2^31 limit, whichever is closer. Dead rows are yellow at 20% of
  the table and red at 50%, once there are at least 1,000.

Dead rows come from the server's statistics. They are not an estimate of bloat. The view covers the
connected database's first 100 tables by transaction ID age. `Enter` on a table opens it. `Tab` and
`Shift-Tab` move between the panes.

## Slow statements

`:slow` lists the 50 statements that have used the most time in total, on the whole server. `Enter`
shows the full text, calls, mean time, rows and block counts.

It needs an extension. In `postgresql.conf`:

```ini
shared_preload_libraries = 'pg_stat_statements'
```

**Restart** PostgreSQL, since a reload is not enough, then run this in the database tusk connects to:

```sql
CREATE EXTENSION pg_stat_statements;
```

Hosted services have a parameter group or database flag for the first step.

Values appear as `$1`, because the server only keeps the shape of a statement. `<insufficient
privilege>` means that the role cannot read other users' statements; grant it `pg_read_all_stats`.
