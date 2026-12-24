---
title: Connections
description: Passwords, short-lived tokens, tunnels and read-only access.
---

A profile says how to reach one database. Give it a `url`, or separate `host`, `port`, `user`,
`database` and `sslmode` fields. Every key is in the [configuration reference](../config/).

## Passwords

Keep them out of the configuration file. tusk takes the first of these that applies:

1. `password_command`, a program that prints the password
2. `password`, or a password in the `url`
3. `PGPASSWORD`
4. `~/.pgpass`, or the file `PGPASSFILE` names

`password_command` cannot be combined with `password` or a password in the `url`.

### Short-lived credentials

`password_command` runs again for every new connection, so expiring tokens keep working:

```yaml
profiles:
  rds:
    host: mydb.abc123.us-east-1.rds.amazonaws.com
    user: iam_monitor
    database: appdb
    sslmode: verify-full     # a token is a secret: be sure who receives it
    password_command:
      - aws
      - rds
      - generate-db-auth-token
      - --hostname=mydb.abc123.us-east-1.rds.amazonaws.com
      - --port=5432
      - --username=iam_monitor
  vault:
    host: db.internal
    user: tusk
    database: appdb
    sslmode: verify-full
    password_command: ["vault", "kv", "get", "-field=password", "secret/tusk/db"]
```

There is no shell. The program is a name on your `PATH` or an absolute path, and the first line it
prints is the password. It has 10 seconds, or `password_command_timeout`. When it fails, tusk reports
only its name and exit status, never its output, so run it by hand to see why.

### pgpass and service files

Leave `password` out and `~/.pgpass` is matched on host, port, database and user, as `psql` does. A
tunnel connects to `127.0.0.1`, which matches no line, so say which line to use:

```yaml
profiles:
  prod:                      # ~/.pgpass: db.internal:5432:appdb:readonly:...
    connect:
      via: kube-port-forward
      target: svc/postgres
    user: readonly
    database: appdb
    pgpass_host: db.internal
```

`service: prod` reads an entry from `~/.pg_service.conf`. Fields on the profile win over the
service's. `service` and `url` cannot be combined.

## Tunnels

Production databases are rarely reachable directly. tusk can open the tunnel, and closes it when it
exits.

Through Kubernetes, with `kubectl`:

```yaml
profiles:
  staging:
    connect:
      via: kube-port-forward
      context: staging           # leave out for the current one
      namespace: databases
      target: svc/postgres       # or a pod, deployment or statefulset
      remote_port: 5432
    user: readonly
    database: appdb
    sslmode: disable
```

With any other command. tusk picks a free port and puts it where you write `{local_port}`:

```yaml
profiles:
  bastion:
    connect:
      via: exec
      command: ["ssh", "-N", "-L", "{local_port}:db.internal:5432", "bastion.example.com"]
    user: readonly
    database: appdb
  cloudsql:
    connect:
      via: exec
      command: ["cloud-sql-proxy", "--port", "{local_port}", "myproject:us-central1:pg"]
    user: readonly
    database: appdb
```

The tunnel supplies the host and port. The profile supplies the rest.

:::caution
A configuration with `password_command` or `via: exec` runs programs as you. tusk refuses to load one
unless you or root own the file and its directory, and nobody else can write to them. The error
prints the `chmod` that fixes it. Windows is not checked.
:::

## Read-only

`readonly: true` on a profile, or `--readonly` for one run, means tusk never cancels or terminates
anything over that connection: not from a key, a rule or the activity pane. The header shows
`READONLY`, and rules still record what they would have done.

This is a promise tusk keeps, not a database privilege. For a guarantee from the server as well, connect
as a role that is not a superuser and does not have `pg_signal_backend`.

## What the role can see

`tusk doctor` checks a connection and prints the `GRANT` for anything missing. Its exit status is `0`
when everything works, `1` when something is limited and `2` when it cannot connect.
`--format json` is for scripts.

- `pg_monitor` shows other users' sessions and statements.
- `pg_signal_backend` allows cancelling and terminating, except for superusers' sessions.
- [`:slow`](../views/#slow-statements) also needs the `pg_stat_statements` extension.

Hosted services often restrict how roles are granted; their documentation says how.
