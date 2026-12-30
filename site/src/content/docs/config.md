---
title: Configuration
description: Every key in config.yaml.
---

Both programs read `~/.config/tusk/config.yaml`, or the file named by `--config` or `TUSK_CONFIG`.
`tusk doctor` and `tusk rules` have no `--config` option, so use `TUSK_CONFIG` with them. An
unknown key is an error, so a typo in `readonly` cannot leave a profile writable.

## Top level

| Key | Means | Default |
| --- | --- | --- |
| `default_profile` | The profile used without `-P` | the only profile, else `default` |
| `profiles` | Profiles by name | |

`clipboard`, `explain`, `skin` and `aliases` can also be set here. A profile's own value wins.
Aliases are combined, and the profile's wins for a name set in both.

## Connection

| Key | Means | Default |
| --- | --- | --- |
| `url` | A connection string, instead of the fields below | |
| `host`, `port` | Where the server is | `localhost`, `5432` |
| `user`, `database` | Whom to connect as, and where to | `postgres` |
| `sslmode` | As in `libpq`: `disable`, `require`, `verify-full` and so on | `disable` |
| `service` | An entry in `~/.pg_service.conf`. The defaults above then do not apply | |
| `password` | The password. See [alternatives](../connect/#passwords) | |
| `password_command` | A program and its arguments that print the password | |
| `password_command_timeout` | How long it may take | `10s` |
| `pgpass_host`, `pgpass_port` | Which `~/.pgpass` line a tunnel uses. Only with `connect`, and `pgpass_port` needs `pgpass_host` | , `5432` |
| `connect` | A [tunnel](#tunnels) | direct |

### Tunnels

Inside `connect`:

| Key | Means | Default |
| --- | --- | --- |
| `via` | `direct`, `kube-port-forward` or `exec` | `direct` |
| `context`, `namespace` | Kubernetes context and namespace | the current ones |
| `target` | `svc/`, `pod/`, `deployment/` or `statefulset/` and a name | |
| `remote_port` | The port in the cluster | `5432` |
| `local_port` | The port on this machine. `0` picks a free one | `0` |
| `command` | For `exec`: the program and its arguments, with `{local_port}` | |

## Actions

| Key | Means | Default |
| --- | --- | --- |
| `readonly` | [Never cancel or terminate](../connect/#read-only) | `false` |
| `confirm_kills` | Ask before `c` and `t` act | `true` |
| `rules` | A list of [rules](#rules) | |
| `protect` | [Sessions to exclude](#protect) from actions | |
| `max_actions_per_tick` | Most rule actions in one evaluation. `0` for no limit | `5` |
| `max_actions_per_minute` | Most rule actions in a minute. `0` for no limit | `30` |
| `notifiers` | [Where `tuskd` reports](../notifications/#settings) | |

### Rules

`name`, `resource`, `when`, `action`, `cooldown`, `dry_run`, `enabled` and `notify`, as described in
[Rules](../rules/).

### Protect

| Key | Means | Default |
| --- | --- | --- |
| `superusers` | Exclude superusers | `true` |
| `replication` | Exclude roles that can replicate | `true` |
| `users` | Other roles to exclude | |
| `apps` | Application names to exclude. `*` matches anything | |
| `self` | Exclude tusk's own sessions. Cannot be turned off | `true` |

### Notifiers

`type`, `url`, `url_env`, `on`, `headers`, `timeout`, `min_interval`, `dedupe` and `allow_insecure`, as
described in [Notifications](../notifications/#settings).

## Display

| Key | Means | Default |
| --- | --- | --- |
| `refresh_interval` | How often to poll, for rules too. At least `500ms` | `2s` |
| `color` | Colour of the profile's name, such as `red` or `#ff8700` | |
| `explain` | `off` removes the [`e` key](../explain/) | `on` |
| `clipboard` | [How to copy](../interface/#copy): `auto`, `osc52`, `native` or `off` | `auto` |
| `skin` | `default`, `dracula`, `nord`, `solarized-dark`, `monokai`, `high-contrast`, or the path of a skin file | `default` |
| `aliases` | Your own names for views, such as `ps: queries`. No spaces in a name. An alias wins over a built-in name | |

Some views poll less often, and never faster than `refresh_interval`: databases and replication
every 5 seconds; slow statements, roles and maintenance every 10; tables and indexes every 30.

A skin file is YAML with any of `name`, `logo`, `label`, `value`, `header_bg`, `table_header`, `fg`, `border`,
`border_active`, `accent`, `ok`, `warning`, `error`, `muted`, `selected_bg`, `selected_fg`, `badge_bg`
and `badge_fg`. Each colour is a name such as `red` or `#RRGGBB`. What you leave out comes from the
default skin. A skin that is not found or does not parse is ignored, and the skin already in use stays:
the default at startup, or the previous profile's after a switch.

`hotkeys` and `plugins` are accepted and checked, but nothing runs them yet. Setting `plugins` only
adds a `P` entry to the key hints. Each is a map of named entries. A hotkey needs `shortCut` and
`command`. A plugin needs `shortCut`, `command` and `scopes`.

## Environment

| Variable | Means |
| --- | --- |
| `TUSK_CONFIG` | The configuration file, unless `--config` is given. A file named either way must exist |
| `DATABASE_URL` | The connection, when there is no configuration file |
| `PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`, `PGSSLMODE` | The same, after `DATABASE_URL` |
| `PGPASSFILE`, `PGSERVICEFILE` | Other places for `~/.pgpass` and `~/.pg_service.conf` |
| `TUSK_NO_SPLASH` | Set to anything to skip the opening animation |
