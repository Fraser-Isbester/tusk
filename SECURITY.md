# Security Policy

## Supported Versions

Security fixes are applied to `main` and released on the latest minor version.

## Reporting a Vulnerability

Please do not open a public GitHub issue for security vulnerabilities.

Report vulnerabilities privately through [GitHub Security Advisories](https://github.com/Fraser-Isbester/tusk/security/advisories/new) or by emailing `fraserisbester@gmail.com`. Include:

- A description of the issue and affected component (`tusk`, `tuskd`, rules engine, config loader, etc.)
- Steps to reproduce or a minimal proof of concept
- Affected version or commit SHA

You can expect an acknowledgment within 72 hours.

## Security Model & Operational Notes

Tusk connects directly to PostgreSQL instances and can cancel queries or terminate sessions. Keep these boundaries in mind when deploying:

- **Least privilege:** Prefer a dedicated monitoring role with `pg_monitor` (and `pg_signal_backend` only if remediation is required) rather than a superuser. `readonly: true` is a client-side guard inside tusk; enforce hard read-only guarantees at the PostgreSQL role level.
- **Credentials & config permissions:** Prefer `password_command`, `~/.pgpass`, `url_env`, or `${VAR}` header expansion over storing secrets in `config.yaml`. Keep `config.yaml` mode `0600`. Configs using `password_command` or `connect.via: exec` are rejected if the file or parent directory is group- or world-writable.
- **EXPLAIN:** Plain `EXPLAIN` (never `ANALYZE`) runs in a rolled-back `BEGIN READ ONLY` transaction on a dedicated connection that is closed immediately after, with mandatory confirmation for privileged roles. Planning can still evaluate `IMMUTABLE`/`STABLE` functions in catalog expressions; set `explain: off` on profiles connecting as a superuser to untrusted schemas.
- **Metrics & health endpoint (`tuskd --listen`):** Serves unauthenticated HTTP without TLS. Bind only to `127.0.0.1` or a trusted private network interface.
- **Audit logging:** Use `tuskd --audit-file <path> --audit-required` when fail-closed, fsynced intent logging is required before any `cancel` or `terminate` action.
