---
title: The interface
description: Views, key bindings, switching, pausing and copying.
---

![The queries view](../../assets/queries.png)

`←` and `→` move between views. `Enter` opens what is selected and `Esc` goes back. `:` jumps to a
view by name, and the start of a name is enough when only one matches.

## Views

| Command | Also | Shows |
| --- | --- | --- |
| `:queries` | `:q`, `:query` | Running queries: duration, what they wait for, who blocks them |
| `:transactions` | `:tx`, `:txn` | Open transactions, oldest first, with lock counts |
| `:sessions` | `:s`, `:session`, `:conn`, `:conns` | Connections grouped by user, application and state |
| `:tables` | `:tbl`, `:table` | Sizes, row counts, dead tuples, vacuum times |
| `:locks` | `:lock` | Pairs of blocked and blocking sessions |
| `:blocking` | `:tree`, `:blockers` | The [blocking tree](../views/#blocking) |
| `:indexes` | `:idx`, `:index` | Index sizes and scan counts |
| `:slow` | `:statements`, `:stmts`, `:pgss`, `:slowqueries`, `:slowquery` | The top 50 statements by [total time](../views/#slow-statements) |
| `:databases` | `:dbs` | Databases, with size and owner |
| `:roles` | `:role` | Roles and their privileges |
| `:replication` | `:repl`, `:wal` | [Standbys, slots and lag](../views/#replication) |
| `:maintenance` | `:vacuum`, `:bloat`, `:maint` | [Vacuum progress and transaction ID age](../views/#maintenance) |
| `:rules` | `:r`, `:rule` | This profile's [rules](../rules/) |
| `:violations` | `:v`, `:violation` | Rule matches and their history |

`Enter` on a database or a role shows its queries. `Enter` on a rule shows its violations. `Enter` on a
table or a violation opens its detail page.

Your own names for views can be added with [`aliases`](../config/#display).

## Keys

| Key | Does |
| --- | --- |
| `↑` `↓`, `j` `k` | Move the selection. `PgUp` and `PgDn` move a page |
| `/` | Filter the rows. `Esc` clears it |
| `Shift` + letter | Sort by a column |
| `Tab`, `Shift-Tab` | Move between panes |
| `c` | [Cancel](../safety/) the selected query |
| `t` | [Terminate](../safety/) the selected session |
| `e` | [Explain](../explain/) the selected statement |
| `y` | Copy the SQL, or the row where there is none |
| `Y` | Copy the whole row or page as `Key: value` lines |
| `p` | Pause or resume the screen |
| `r` | Refresh once, also while paused |
| `Ctrl-E` | Show or hide the full header |
| `Ctrl-Y` | Open the assistant |
| `?` or `h` | Help |
| `q` or `Ctrl-C` | Quit |

In the rules view, `n` makes a rule, `e` edits the selected one, `d` deletes it and `Space` turns it on
or off.

## Switch profile or database

`:profile` lists the profiles in your configuration, and `:db` the databases on this server.
`:profile prod` and `:db orders` go straight there. `:ctx` and `:context` are other names for `:profile`, and
`:database` for `:db`.

tusk opens the new connection first. If it fails, the current session stays open. If it succeeds, all
views are reset, including the list of violations. `:profile` brings that profile's rules and
`readonly` setting. `:db` keeps the current ones and **applies the same rules to the new database**.

## Pause

`p` stops the screen from updating. A red `PAUSED` badge shows the age of the data.
**Rules keep running, and acting, while the screen is paused.**

## Connection status

The status bar shows one of:

- `● ok`: all fetches succeed.
- `DEGRADED`: some fetches fail. The failing ones are listed.
- `DISCONNECTED`: all fetches fail. tusk retries until the server is back.

A view that cannot refresh keeps its last good rows under a red border marked `STALE`, with the
reason. A view that never loaded shows `ERROR`.

## Copy

`y` copies SQL exactly as the server reports it. `Y` also copies the surrounding details,
and masks anything that looks like a password in a connection string. Control characters are removed
from both.

By default tusk asks your terminal to do the copying (OSC 52), which works over SSH, and on a local
machine also runs `pbcopy`, `wl-copy`, `xclip` or `xsel`. If nothing is copied:

- In tmux, run `set -g set-clipboard on`.
- In iTerm2, allow applications in the terminal to access the clipboard.
- In a terminal without OSC 52, such as GNOME Terminal or GNU screen, set `clipboard: native`.

Terminals limit what they accept, so text beyond about 55 KB is cut and marked as truncated. The local
tools copy everything.

## The assistant

`Ctrl-Y` opens a side panel. Press it again to fill the screen, and once more to close it. `Esc` also closes it.

The assistant is a set of fixed lookups, not a language model. It matches words such as "active
queries", "blocking", "vacuum" or "explain SELECT ..." and answers from the connected server. It makes
no other requests.
