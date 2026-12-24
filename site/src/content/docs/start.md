---
title: Get started
description: Install tusk, try it without a database, then connect it to yours.
---

tusk is one binary. It connects to PostgreSQL 14 through 18 as an ordinary client and installs
nothing on the server.

## Install

With [Homebrew](https://brew.sh) on macOS or Linux:

```sh
brew install --cask fraser-isbester/tap/tusk
```

This also installs [`tuskd`](../daemon/), the daemon that enforces rules without a terminal.

Debian, Ubuntu, Fedora and RHEL packages, Windows archives and plain tarballs are on the
[releases page](https://github.com/Fraser-Isbester/tusk/releases). Install a package with
`sudo apt install ./tusk_*.deb` or `sudo dnf install ./tusk_*.rpm`.

From source, with Go 1.26 or newer:

```sh
go install github.com/fraser-isbester/tusk/cmd/tusk@latest
go install github.com/fraser-isbester/tusk/cmd/tuskd@latest
```

## Try it without a database

```sh
tusk --demo
```

This is the real interface on a simulated server. Nothing connects and no configuration is read.
An idle transaction is holding locks, and three sessions are stuck behind it:

1. Type `:blocking` and press `Enter`. The session at the top of the tree is the cause.
2. Press `Enter` on it to see its transaction, then `t` to terminate it, and `y` to confirm.
3. Type `:blocking` again. The queue has drained.

## Connect to yours

```sh
tusk 'postgres://user@localhost:5432/mydb'
```

With no argument, tusk uses the default profile in `~/.config/tusk/config.yaml`. With no config file
it uses `DATABASE_URL`, then the usual `PG*` variables. If it cannot connect, it opens a setup screen that tests
the details you enter and saves them as a profile.

```yaml
# ~/.config/tusk/config.yaml
default_profile: dev

profiles:
  dev:
    url: postgres://postgres@localhost:5432/mydb?sslmode=disable
  production:
    host: db.example.com
    user: tusk
    database: prod
    sslmode: verify-full
    readonly: true      # look, never cancel or terminate
    color: red          # hard to mistake for dev
```

```sh
tusk -P production
```

[Connections](../connect/) covers passwords, tunnels and cloud databases.

## Give it a role

Any role that can log in works, but PostgreSQL hides other users' queries from ordinary roles. This
is enough for everything tusk does:

```sql
CREATE ROLE tusk LOGIN;
GRANT pg_monitor TO tusk;          -- see other sessions
GRANT pg_signal_backend TO tusk;   -- cancel and terminate them; leave out to only look
```

Then ask tusk what the role can and cannot do. It prints the exact `GRANT` for anything missing:

```sh
tusk doctor -P production
```

## Next

- [The interface](../interface/): views and keys.
- [Rules](../rules/): let tusk notice, or act, for you.
