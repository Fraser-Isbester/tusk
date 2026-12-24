---
title: The interface
description: Every view and key, and how to switch, filter, copy and pause.
---

![The queries view](../../assets/queries.png)

`←` and `→` move between views. `Enter` opens what is selected and `Esc` goes back. `:` jumps to a
view by name, and the start of a name is enough when only one matches.

## Views

| Command | Also | Shows |
| --- | --- | --- |
| `:queries` | `:q` | Running queries: duration, what they wait for, who blocks them |
| `:transactions` | `:tx` | Open transactions, oldest first, with lock counts |
| `:sessions` | `:s` | Connections grouped by user, application and state |
| `:tables` | `:tbl` | Sizes, row counts, dead tuples, vacuum times |
| `:locks` | `:lock` | Pairs of blocked and blocking sessions |
| `:blocking` | `:tree` | The [blocking tree](../views/#blocking) |
| `:indexes` | `:idx` | Index sizes and scan counts |
| `:slow` | `:statements` | The top 50 statements by [total time](../views/#slow-statements) |
| `:databases` | `:dbs` | Databases, with size and owner |
| `:roles` | `:role` | Roles and their privileges |
| `:replication` | `:repl`, `:wal` | [Standbys, slots and lag](../views/#replication) |
| `:maintenance` | `:vacuum` | [Vacuum progress and transaction ID age](../views/#maintenance) |
| `:rules` | `:r` | This profile's [rules](../rules/) |
| `:violations` | `:v` | What the rules caught, and what happened next |

`Enter` on a database or a role shows its queries. `Enter` on a rule shows its violations.

## Keys

| Key | Does |
| --- | --- |
| `/` | Filter the rows. `Esc` clears it |
| `Shift` + letter | Sort by a column |
| `Tab` | Move between panes |
| `c` | [Cancel](../safety/) the selected query |
| `t` | [Terminate](../safety/) the selected session |
| `e` | [Explain](../explain/) the selected statement |
| `y` | Copy the SQL, or the row where there is none |
| `Y` | Copy the whole row or page as `Key: value` lines |
| `p` | Pause or resume the screen |
| `r` | Refresh once, also while paused |
| `Ctrl-E` | Show or hide the full header |
| `Ctrl-Y` | Open the assistant |
| `?` | Help |
| `q` | Quit |

In the rules view, `n` makes a rule, `e` edits the selected one, `d` deletes it and `Space` turns it on
or off.

## Switch profile or database

`:profile` lists the profiles in your configuration, and `:db` the databases on this server.
`:profile prod` and `:db orders` go straight there.

The new connection is made first, so if it fails you are still where you were. Once it succeeds,
everything starts afresh, including the list of violations. `:profile` brings that profile's rules and
`readonly` setting. `:db` keeps the current ones and **applies the same rules to the new database**.

## Pause

`p` freezes the screen so that you can read it, and a red `PAUSED` badge shows how old the data is.
**Rules keep running, and acting, while the screen is paused.**

## Is the data fresh?

The status bar always says:

- `● ok`: every fetch works.
- `DEGRADED`: some fail, and it names them.
- `DISCONNECTED`: all fail. tusk keeps retrying, so there is nothing to restart.

A view that cannot refresh keeps its last good rows under a red border marked `STALE`, with the
reason. A view that never loaded says `ERROR`. So an empty table means there is nothing to show, not that something failed.

## Copy

`y` copies SQL exactly as the server reports it. `Y` is meant for sharing: it adds the details around
it and masks anything that looks like a password in a connection string. Control characters are removed
from both.

By default tusk asks your terminal to do the copying (OSC 52), which works over SSH, and on a local
machine also runs `pbcopy`, `wl-copy`, `xclip` or `xsel`. If nothing arrives:

- In tmux, run `set -g set-clipboard on`.
- In iTerm2, allow applications in the terminal to access the clipboard.
- In a terminal without OSC 52, such as GNOME Terminal or GNU screen, set `clipboard: native`.

Terminals limit what they accept, so text beyond about 75 KB is cut and marked as truncated. The local
tools copy everything.

## The assistant

`Ctrl-Y` opens a side panel. Press it again to fill the screen, and once more to close it. The assistant is a set of canned lookups, not a language model: it
matches words such as "active queries", "blocking", "vacuum" or "explain SELECT ..." and answers from
the data tusk already has. It sends nothing anywhere.
