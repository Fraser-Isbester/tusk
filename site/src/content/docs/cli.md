---
title: tusk command
description: Every tusk command, option and exit code.
---

`tusk` alone opens the interface. The other commands print and exit.

<!-- Generated from --help by labs-cli-docs. Do not edit below. -->

## tusk

```text wrap
A k9s-style terminal UI for real-time PostgreSQL management.

Inside the TUI, :profile (or :ctx) switches to another configured profile and
:db (or :database) to another database on the current server.

Usage:
  tusk [connection-string] [flags]
  tusk [command]

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  demo        Try tusk against a simulated server (same as --demo)
  doctor      Check that the connecting role has the privileges tusk needs
  help        Help about any command
  rules       Validate, bootstrap and test rules (only `test` connects, read-only)

Flags:
      --config string      config file path (default $TUSK_CONFIG, else ~/.config/tusk/config.yaml)
      --demo               run against a simulated in-memory server: no database, no config, nothing connected
      --demo-seed int      seed of the simulated server (same seed, same scenario) (default 1)
  -h, --help               help for tusk
  -P, --profile string     connection profile name from config file
      --readonly           never cancel or terminate backends (rule actions become dry-run); implied by readonly: true in a profile
      --refresh duration   refresh interval, overriding the profile's refresh_interval (min 500ms, default 2s)
  -v, --version            version for tusk

Use "tusk [command] --help" for more information about a command.
```

## tusk demo

```text wrap
Runs the full TUI against a deterministic in-memory simulation: steady traffic, a slow
query, an idle-in-transaction session with a blocking chain behind it, dry-run rules
recording violations, a running vacuum and wobbling replication lag. Cancel and
terminate act on the simulation. Nothing is read from your config and nothing connects.

Usage:
  tusk demo [flags]

Flags:
      --demo-seed int      seed of the simulated server (default 1)
  -h, --help               help for demo
      --refresh duration   refresh interval (min 500ms)
```

## tusk doctor

```text wrap
Connects and reports which tusk features are available to the connecting role.
Exit status: 0 fully capable, 1 degraded, 2 connection or configuration failure.

Usage:
  tusk doctor [connection-string] [flags]

Flags:
      --format string    output format: text or json (default "text")
  -h, --help             help for doctor
  -P, --profile string   connection profile name from config file
```

## tusk rules

```text wrap
Validate, bootstrap and test rules (only `test` connects, read-only)

Usage:
  tusk rules [command]

Available Commands:
  init        Add the commented starter rule pack to a profile
  test        Show what a profile's rules would match right now, without acting
  validate    Compile and lint rules without connecting to a database

Flags:
  -h, --help   help for rules

Use "tusk rules [command] --help" for more information about a command.
```

## tusk rules init

```text wrap
Add the starter rule pack (all rules dry_run: true) to a profile.

With --print, write the YAML to stdout and touch nothing. Otherwise append the
rules to the profile in the config file, but only if that profile has no rules
yet: existing rules are never overwritten or reordered.

Exit codes:
  0  rules added (or printed)
  1  refused: the profile already has rules
  2  usage error, unknown profile, or the config could not be read or written

Usage:
  tusk rules init [flags]

Flags:
  -h, --help             help for init
      --print            print the starter rules to stdout instead of editing the config
  -P, --profile string   profile to add rules to (default: the default profile)
```

## tusk rules test

```text wrap
Evaluate rules once against the live database and print the resources each
would act on, and with which action. Nothing is ever canceled or terminated:
the command only reads pg_stat_activity and pg_locks, and has no code path to
an action. Rules are evaluated even if disabled, so you can test before
enabling.

Rules (and the connection) come from the profile given with -P, or the default
profile. A connection string argument overrides the profile's connection but
the rules still come from the profile.

With --watch, sample at the profile's refresh_interval (default 2s) for the
given duration, de-duplicate matches by resource identity, and report how many
samples each matched.

Exit codes:
  0  the rules ran (matches are not an error)
  1  a rule failed validation or had CEL evaluation errors
  2  usage error, unknown profile or rule, no rules, or the database
     could not be reached

Usage:
  tusk rules test [connection-string] [flags]

Flags:
      --format string      output format: human or json (default "human")
  -h, --help               help for test
  -P, --profile string     profile whose rules to test (default: the default profile)
      --rule stringArray   only test the named rule (repeatable)
      --watch duration     sample for this long (e.g. 30s) instead of taking one snapshot
```

## tusk rules validate

```text wrap
Compile every rule with the same CEL environments the engine uses and report
problems: unknown resource or action, CEL compile/type errors, non-bool
expressions, bad cooldowns, duplicate names, and (as warnings/info) risky or
disabled rules. Validates the default profile unless -P or --all is given.

Exit codes:
  0  no errors (and no warnings when --strict is set)
  1  one or more error findings (or warnings under --strict)
  2  usage error, unknown profile, or the config could not be loaded

Usage:
  tusk rules validate [flags]

Flags:
      --all              validate every profile in the config
      --format string    output format: human or json (default "human")
  -h, --help             help for validate
  -P, --profile string   profile to validate (default: the default profile)
      --strict           treat warnings as failures
```
