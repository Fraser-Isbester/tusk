---
title: tuskd command
description: Every tuskd option.
---

[The daemon](../daemon/) explains how to run it. `SIGHUP` reloads the configuration, and `SIGINT` or
`SIGTERM` stops it cleanly.

<!-- Generated from --help by labs-cli-docs. Do not edit below. -->

## tuskd

```text wrap
A lightweight daemon that polls PostgreSQL and evaluates rules without any TUI dependencies.

Usage:
  tuskd [flags]

Flags:
      --audit-file string   append JSON-lines audit events to this file (created 0600); '-' writes to stdout (default "-")
      --audit-required      fail closed: never send a cancel or terminate unless its intent was first written and fsynced to --audit-file (requires --audit-file)
      --config string       config file path (default $TUSK_CONFIG, else ~/.config/tusk/config.yaml)
  -h, --help                help for tuskd
  -i, --interval duration   polling interval (default 2s)
      --listen string       serve /metrics, /healthz and /readyz on this address, e.g. 127.0.0.1:9187 (no TLS or auth; bind to localhost or a private interface); empty disables
      --log-format string   operational log format on stderr: text or json (default "text")
  -P, --profile string      connection profile name from config file
      --readonly            never cancel or terminate backends (rule actions become dry-run); implied by readonly: true in the profile
  -v, --version             version for tuskd
```
