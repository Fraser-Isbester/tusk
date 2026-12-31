---
title: The daemon
description: Run rules without a terminal, under systemd, Docker or Kubernetes.
---

`tuskd` runs a profile's [rules](../rules/) without a terminal. It reads the same configuration file
as `tusk` and comes with it.

```sh
tuskd -P production
```

The profile needs at least one rule. Run only one `tuskd` per database, because each instance acts independently.

It reads the file named by `--config`, else by `TUSK_CONFIG`, else `~/.config/tusk/config.yaml`. Rules are
evaluated every 2 seconds, which `--interval` changes. The [tuskd command](../tuskd/) page lists every option.

## systemd

The `.deb` and `.rpm` packages install a `tuskd` service and a `tusk` user, and start nothing. The
service reads its own configuration, not yours:

```sh
sudo install -d -o tusk -g tusk -m 0700 /var/lib/tusk/.config/tusk
sudo install -o tusk -g tusk -m 0600 ~/.config/tusk/config.yaml /var/lib/tusk/.config/tusk/
sudo systemctl enable --now tuskd
```

It runs the profile named `production`. To change that, override `ExecStart` with
`sudo systemctl edit tuskd`. If you installed from a tarball, the unit is
[in the repository](https://github.com/Fraser-Isbester/tusk/blob/main/packaging/tuskd.service).

## Containers

```sh
docker run --rm \
  -v "$PWD/config.yaml:/etc/tusk/config.yaml:ro" \
  ghcr.io/fraser-isbester/tuskd:latest -P production
```

The image is for `amd64` and `arm64`, and is tagged `latest`, `<major>.<minor>` and by exact version. It
runs as user 65532, who must be able to read the file. The image sets `TUSK_CONFIG` to
`/etc/tusk/config.yaml`, so mount the file there. It has no `kubectl` or `ssh`, so it needs a database it can reach directly.

For Kubernetes, start from
[this Deployment](https://github.com/Fraser-Isbester/tusk/blob/main/examples/kubernetes/tuskd.yaml).
It keeps the configuration in a Secret, since that is where the password is.

## Monitoring

```sh
tuskd -P production --listen 127.0.0.1:9187
```

| Path | Answers |
| --- | --- |
| `/metrics` | [Prometheus metrics](../metrics/) |
| `/healthz` | `200` while the process is up |
| `/readyz` | `200` while it can see the database, otherwise `503` and why |

Use `/readyz` to detect a daemon that is running but cannot read the database. It answers `503` until the first
evaluation has finished, when the last evaluation could not read something, and when the last good evaluation
is older than three intervals (at least 10 seconds). With `--audit-required` it also answers `503` while the
[audit log](../audit/#require-audit-records) is failing.

Without `--listen`, nothing is served. There is no TLS or authentication, so listen on localhost or a private
address only.

`tuskd` logs to standard error. `--log-format json` makes that machine-readable. Rule events go
to a separate [audit log](../audit/).

## Reloading configuration

`tuskd` re-reads the file when it receives `SIGHUP`:

```sh
sudo systemctl reload tuskd
```

Rules, notifiers, `protect` and the action caps change together, between two evaluations. If anything in
the new file is wrong, `tuskd` logs why and keeps the old rules. The audit file is reopened as well, so that it can be rotated.

Connection settings, `readonly` and command-line flags need a restart. `tuskd` warns when the first two have
changed.
