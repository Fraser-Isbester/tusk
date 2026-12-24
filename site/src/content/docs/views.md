---
title: Reading the views
description: What the blocking, replication, maintenance and slow statement views are telling you.
---

## Blocking

![The blocking tree](../../assets/blocking.png)

`:blocking` answers one question: who is the cause? Each session at the top of a tree holds a lock that
others need and waits for nobody. Below it is everything stuck behind it. The tree holding up the most
sessions comes first.

- `IDLE IN TXN` marks a cause that is not even working: its application opened a transaction and left.
- A session blocked by several others appears under each, dimmed after the first.
- `CYCLE` marks sessions that wait for each other: a deadlock, which PostgreSQL will break by itself.
- `prepared xact` is a prepared transaction. It holds locks but has no session to terminate. Look in
  `pg_prepared_xacts`.

This view only shows. Press `Enter` on a session, then act from there. The `/` filter keeps the blockers
above whatever it matches.

## Replication

On a **primary**, `:replication` lists each standby and how far behind it is, in bytes and in time.
Below are the replication slots, sorted by how much WAL each forces the server to keep.

An **inactive slot that retains WAL** is highlighted, in red from 1 GiB. Nobody is reading it and the
server cannot delete what it holds, which is how replication fills a disk. `unreserved` and `lost` slots
are red too.

On a **standby** it shows the receiver, WAL received against WAL replayed, and the replay delay. That
delay is the age of the last replayed commit, so it also grows when the primary has nothing to do. tusk
adds `(idle?)` when everything received has been replayed.

`hidden` means that the role may not see other roles' standbys. Grant it `pg_monitor`.

## Maintenance

![The maintenance view](../../assets/maintenance.png)

`:maintenance` answers whether vacuum is keeping up, and what is stopping it.

- **Running maintenance**: progress of `VACUUM`, `ANALYZE`, `CREATE INDEX` and `CLUSTER`. An autovacuum
  running to prevent wraparound is red.
- **Database XID age**: how close each database is to a forced vacuum, and to the 2^31 limit where the
  server stops accepting writes.
- **Oldest xmin holders**: what prevents dead rows from being removed. Usually a forgotten transaction, a
  slot, or a standby's feedback. End the first one and vacuum can go on.
- **Tables**: yellow at 50% of the transaction ID limit and red at 80%. Dead rows are yellow at 20% of
  the table and red at 50%, once there are at least 1,000.

Dead rows come from the server's statistics. They are not an estimate of bloat. The view covers the
connected database's first 100 tables by transaction ID age.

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
