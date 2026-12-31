---
title: Get started
description: Install tusk, try the demo, and connect to a database.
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

## Try the demo

```sh
tusk --demo
```

`tusk demo` does the same. The demo runs the full interface against a simulated server. It makes no connections and reads no
configuration. In the simulation, an idle transaction holds locks that three sessions are waiting for:

1. Type `:blocking` and press `Enter`. The session at the top of the tree holds the locks.
2. Press `Enter` on it to see its transaction, then `t` to terminate it, and `y` to confirm.
3. Type `:blocking` again. No sessions are blocked.

## Connect to a database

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
    readonly: true      # no cancel or terminate
    color: red          # profile name color in the header
```

```sh
tusk -P production
```

| Flag | Does |
| --- | --- |
| `-P`, `--profile` | Use a named profile |
| `--config` | Read another configuration file. `TUSK_CONFIG` does the same |
| `--readonly` | Never cancel or terminate. Rule actions become dry runs |
| `--refresh` | Set the refresh interval. The default is `2s` and the minimum `500ms` |

[Connections](../connect/) covers passwords, tunnels and cloud databases.

## Create a role

Any role that can log in works, but PostgreSQL hides other users' queries from unprivileged roles.
These grants cover everything except plans:

```sql
CREATE ROLE tusk LOGIN;
GRANT pg_monitor TO tusk;          -- see other sessions
GRANT pg_signal_backend TO tusk;   -- cancel and terminate them (optional)
```

To [explain](../explain/) a statement, the role also needs that statement's own privileges, such as
`SELECT` on its tables and `USAGE` on their schema.

`tusk doctor` checks what the role can do and prints the `GRANT` for anything missing:

```sh
tusk doctor -P production
```

## Next

- [The interface](../interface/): views and keys.
- [Rules](../rules/): log, cancel or terminate automatically.
