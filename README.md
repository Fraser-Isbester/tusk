[![CI](https://github.com/Fraser-Isbester/tusk/actions/workflows/ci.yml/badge.svg)](https://github.com/Fraser-Isbester/tusk/actions/workflows/ci.yml)

# Tusk

A k9s-style terminal UI and headless daemon for real-time PostgreSQL monitoring and policy-based remediation. Not a SQL client — a tool for observing live database activity and acting when queries, transactions, or locks misbehave.

<p align="center">
  <img src="assets/tusk-queries-view.png" width="700" alt="Tusk queries view" />
  <br/>
  <img src="assets/tusk-tx-detail.png" width="700" alt="Tusk transaction detail view" />
</p>

## Quickstart

Try Tusk immediately with no database or config file using the built-in simulated server:

```bash
tusk --demo
```

`tusk --demo` runs the real TUI against a deterministic, in-memory Postgres scenario (slow queries, an idle-in-transaction blocker with waiters, dry-run rule violations, active vacuum, and wobbling replication lag). Press `←`/`→` to switch views, `Enter` to inspect, `e` for EXPLAIN, `y` to copy, or `t` on a blocker to watch the lock queue drain.

Connect to a real PostgreSQL instance (14–18):

```bash
# Direct connection
tusk 'postgres://user:pass@localhost:5432/mydb'

# Named profile from ~/.config/tusk/config.yaml
tusk -P production

# Check role permissions and feature availability
tusk doctor -P production

# Override polling interval (minimum 500ms, default 2s)
tusk -P production --refresh 5s
```

If no connection can be established on first run, Tusk opens an interactive setup screen to validate and save a profile.

## Install

**Homebrew (macOS / Linux):**
```bash
brew install --cask fraser-isbester/tap/tusk
```

**From source (Go 1.26+):**
```bash
go install github.com/fraser-isbester/tusk/cmd/tusk@latest
go install github.com/fraser-isbester/tusk/cmd/tuskd@latest
```

**Debian / Ubuntu / Fedora / RHEL:**
Download the `.deb` or `.rpm` from [GitHub Releases](https://github.com/fraser-isbester/tusk/releases) and install with `sudo apt install ./tusk_*.deb` or `sudo dnf install ./tusk_*.rpm`. Packages include `tusk`, `tuskd`, and a `tuskd.service` systemd unit (disabled by default).

**Windows & tarballs:**
Pre-built `.zip` (Windows amd64/arm64) and `.tar.gz` archives are published on [GitHub Releases](https://github.com/fraser-isbester/tusk/releases).

**Container (`tuskd`):**
```bash
docker run --rm \
  -v "$PWD/config.yaml:/etc/tusk/config.yaml:ro" \
  ghcr.io/fraser-isbester/tuskd:latest -P production
```

## Core Features

- **12 live database views** — `:queries`, `:transactions`, `:sessions`, `:locks`, `:blocking` (root-blocker tree), `:tables`, `:indexes`, `:slow` (`pg_stat_statements`), `:databases`, `:roles`, `:replication` (primaries, standbys, slots), and `:maintenance` (running vacuum/index builds, XID age, xmin holders), plus `:rules` and `:violations`.
- **CEL rules engine & auto-remediation** — Define YAML policies using [CEL](https://cel.dev/) expressions to `log`, `cancel`, or `terminate` offending queries, transactions, or locks, with per-target cooldowns, dry-run mode, violation audit timelines, and built-in safety guards (`protect.superusers`, `protect.replication`, `protect.self`, rate caps, `readonly: true`).
- **Headless daemon (`tuskd`)** — Enforces the same profile rules continuously under systemd or Kubernetes, with JSONL audit logs (`--audit-required` fail-closed fsynced intent gate), Prometheus `/metrics`, `/healthz`, `/readyz`, Slack/webhook notifications, and `SIGHUP` hot-reload.
- **Safe inspection & actions** — Split-pane detail views, plain `EXPLAIN` (`e`) in a rolled-back read-only transaction on a throwaway connection, identity-pinned `c`/`t` cancel/terminate confirmations, OSC 52 + native clipboard (`y`/`Y`), pause (`p`) / refresh (`r`), and `:profile` / `:db` hot switching.
- **VPC & credential support** — Built-in `kubectl port-forward` and arbitrary `exec` tunnels (SSH bastion, Cloud SQL Auth Proxy), plus `password_command` (AWS IAM / Vault tokens), `~/.pgpass`, and `~/.pg_service.conf`.
- **Diagnostics (`tusk doctor`)** — Verifies connection capabilities (`pg_monitor`, `pg_signal_backend`, `pg_stat_statements`) and prints exact `GRANT` statements for anything missing.

## Configuration & Rules Example

`~/.config/tusk/config.yaml`:

```yaml
default_profile: dev

profiles:
  dev:
    url: "postgres://postgres:postgres@localhost:5432/mydb?sslmode=disable"
    readonly: false
    rules:
      - name: kill-idle-in-txn
        resource: transaction
        when: "state == 'idle in transaction' && xact_duration > duration('5m')"
        action: terminate
        cooldown: 5m
        dry_run: true
```

Scaffold, validate offline, and dry-run test rules against a live server without acting:

```bash
tusk rules init -P dev
tusk rules validate --all --strict
tusk rules test -P dev --watch 30s
```

Minimal PostgreSQL monitoring role:

```sql
CREATE ROLE tusk LOGIN;
GRANT pg_monitor TO tusk;          -- read other sessions' stats and queries
GRANT pg_signal_backend TO tusk;   -- optional: required only to cancel/terminate
```

## Documentation

**[fraser.isbester.com/labs/tusk](https://fraser.isbester.com/labs/tusk/)**

- [Get started](https://fraser.isbester.com/labs/tusk/start/) and [the interface](https://fraser.isbester.com/labs/tusk/interface/): views, keys, copying, pausing.
- [Connections](https://fraser.isbester.com/labs/tusk/connect/) and every [configuration key](https://fraser.isbester.com/labs/tusk/config/).
- [Rules](https://fraser.isbester.com/labs/tusk/rules/), their [fields](https://fraser.isbester.com/labs/tusk/rule-reference/), and the [safety limits](https://fraser.isbester.com/labs/tusk/safety/) on every action. [Explain](https://fraser.isbester.com/labs/tusk/explain/) has a risk of its own.
- [The daemon](https://fraser.isbester.com/labs/tusk/daemon/): systemd, containers, [metrics](https://fraser.isbester.com/labs/tusk/metrics/), [notifications](https://fraser.isbester.com/labs/tusk/notifications/) and the [audit log](https://fraser.isbester.com/labs/tusk/audit/).
- [Contributing](CONTRIBUTING.md) and [Security Policy](SECURITY.md).

The pages are in [`site/src/content/docs`](site/src/content/docs).

## Development

```bash
go build ./cmd/tusk ./cmd/tuskd   # build CLI and daemon
go test ./...                     # unit tests (integration tests skip without PG)
task db:up                        # start local Postgres in Docker
task test:integration             # run full suite including live Postgres specs
```
