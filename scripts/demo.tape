# Renders assets/tusk-demo.gif: a ~30s tour of tusk against the simulated server.
#
#   task demo:gif        (needs vhs: https://github.com/charmbracelet/vhs)
#
# The scenario is seeded and on a virtual clock, so every render shows the same
# story: a slow query, an idle-in-transaction session holding locks with a chain
# of waiters behind it, a dry-run rule recording violations, a running vacuum,
# and replication lag. Nothing connects and no config is read.

Output assets/tusk-demo.gif

Require tusk

Set Shell "bash"
Set FontSize 14
Set Width 1400
Set Height 800
Set Padding 12
Set Theme "Catppuccin Mocha"
Set TypingSpeed 60ms

# The binary is on PATH under the name tusk; --demo-seed pins the scenario.
Type "tusk --demo --demo-seed 1"
Enter
Sleep 4s

# Queries: steady traffic and the slow analyst query.
Sleep 3s

# Walk the views with the arrow keys.
Right
Sleep 2s

# Transactions: the oldest is the idle-in-transaction session holding the locks.
Right
Sleep 3s

# Blocking: the chain of waiters behind it.
Type ":blocking"
Enter
Sleep 4s

# Back to transactions and terminate the blocker; the chain drains.
Type ":transactions"
Enter
Sleep 2s
Type "t"
Sleep 1500ms
# The kill asks first; y confirms.
Type "y"
Sleep 1s
Type ":blocking"
Enter
Sleep 4s

# Violations: the dry-run rules recorded the holder and the slow query.
Type ":violations"
Enter
Sleep 4s

# Maintenance: the running vacuum and the XID age table.
Type ":maintenance"
Enter
Sleep 3s

# Replication: lag wobbling on the standbys.
Type ":replication"
Enter
Sleep 3s

Type "q"
Sleep 500ms
