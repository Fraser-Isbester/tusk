package view

import (
	"slices"
	"strings"
)

// Command represents a colon-command with a canonical name, aliases, and the
// view it maps to.
type Command struct {
	Name     string
	Aliases  []string
	ViewName string
}

// CommandRegistry holds all registered colon-commands.
type CommandRegistry struct {
	commands    []Command
	userAliases map[string]string
}

// NewCommandRegistry creates a CommandRegistry populated with the MVP commands.
func NewCommandRegistry() *CommandRegistry {
	return &CommandRegistry{
		commands: []Command{
			{Name: "queries", Aliases: []string{"query", "q"}, ViewName: "queries"},
			{Name: "transactions", Aliases: []string{"txn", "tx"}, ViewName: "transactions"},
			{Name: "sessions", Aliases: []string{"s", "session", "conn", "conns"}, ViewName: "sessions"},
			{Name: "tables", Aliases: []string{"table", "tbl"}, ViewName: "tables"},
			{Name: "locks", Aliases: []string{"lock"}, ViewName: "locks"},
			{Name: "blocking", Aliases: []string{"tree", "blockers"}, ViewName: "blocking"},
			{Name: "indexes", Aliases: []string{"idx", "index"}, ViewName: "indexes"},
			{Name: "slow", Aliases: []string{"slowqueries", "slowquery", "statements", "stmts", "pgss"}, ViewName: "slow"},
			{Name: "databases", Aliases: []string{"dbs"}, ViewName: "databases"},
			{Name: "roles", Aliases: []string{"role"}, ViewName: "roles"},
			{Name: "replication", Aliases: []string{"repl", "wal"}, ViewName: "replication"},
			{Name: "maintenance", Aliases: []string{"vacuum", "bloat", "maint"}, ViewName: "maintenance"},
			{Name: "rules", Aliases: []string{"r", "rule"}, ViewName: "rules"},
			{Name: "violations", Aliases: []string{"violation", "v"}, ViewName: "violations"},
		},
	}
}

// SetAliases replaces the user-configured command aliases (alias -> target
// command or view name). Keys and values are normalized to lowercase.
func (r *CommandRegistry) SetAliases(aliases map[string]string) {
	if len(aliases) == 0 {
		r.userAliases = nil
		return
	}
	r.userAliases = make(map[string]string, len(aliases))
	for k, v := range aliases {
		a := strings.ToLower(strings.TrimSpace(k))
		t := strings.ToLower(strings.TrimSpace(v))
		if a != "" && t != "" {
			r.userAliases[a] = t
		}
	}
}

// Match performs a fuzzy-prefix match on the input against all command names
// and aliases. It returns the view name of the matched command and true if a
// unique match is found. If the input is ambiguous or matches nothing, it
// returns ("", false).
//
// Examples:
//
//	"q"    -> ("queries", true)
//	"t"    -> ("tables", true)
//	"dash" -> ("dashboard", true)
func (r *CommandRegistry) Match(input string) (string, bool) {
	input = strings.TrimSpace(strings.ToLower(input))
	if input == "" {
		return "", false
	}

	// Resolve user-configured aliases first (single hop to prevent cycles).
	if target, ok := r.userAliases[input]; ok {
		input = target
	}

	// An exact name or alias always wins, so a single letter that was once a
	// unique prefix (:r, :s) keeps meaning what it did as views are added.
	for i := range r.commands {
		cmd := &r.commands[i]
		if strings.EqualFold(cmd.Name, input) || slices.ContainsFunc(cmd.Aliases, func(a string) bool { return strings.EqualFold(a, input) }) {
			return cmd.ViewName, true
		}
	}

	var matched *Command
	matchCount := 0

	for i := range r.commands {
		cmd := &r.commands[i]
		if matchesPrefix(cmd.Name, input) {
			matched = cmd
			matchCount++
			continue
		}
		for _, alias := range cmd.Aliases {
			if matchesPrefix(alias, input) {
				matched = cmd
				matchCount++
				break
			}
		}
	}

	// Deduplicate: multiple aliases of the same command should count as one match.
	// Re-check with uniqueness by view name.
	if matchCount > 1 {
		seen := make(map[string]struct{})
		for i := range r.commands {
			cmd := &r.commands[i]
			if matchesPrefix(cmd.Name, input) {
				seen[cmd.ViewName] = struct{}{}
			}
			for _, alias := range cmd.Aliases {
				if matchesPrefix(alias, input) {
					seen[cmd.ViewName] = struct{}{}
					break
				}
			}
		}
		if len(seen) == 1 {
			return matched.ViewName, true
		}
		return "", false
	}

	if matchCount == 1 {
		return matched.ViewName, true
	}

	return "", false
}

// matchesPrefix returns true if candidate starts with prefix (case-insensitive).
func matchesPrefix(candidate, prefix string) bool {
	return len(candidate) >= len(prefix) && strings.EqualFold(candidate[:len(prefix)], prefix)
}

// CommandKind says what a parsed command does.
type CommandKind int

const (
	// CmdNone is input that names nothing.
	CmdNone CommandKind = iota
	// CmdView opens a view.
	CmdView
	// CmdProfile is :profile / :ctx: pick or switch the profile.
	CmdProfile
	// CmdDatabase is :db / :database: pick or switch the database.
	CmdDatabase
)

// ParsedCommand is a command line understood.
type ParsedCommand struct {
	Kind CommandKind
	// View is the view name for CmdView.
	View string
	// Arg is what followed the command word, with its case kept (profile and
	// database names are case sensitive); empty when there was none.
	Arg string
}

var (
	profileWords  = []string{"profile", "profiles", "ctx", "context"}
	databaseWords = []string{"db", "database"}
)

// Parse understands a command line. The switch commands match their words
// exactly (so :databases stays the databases view and :d stays ambiguous) and
// take an optional argument; anything else is a single word matched to a view
// by Match.
func (r *CommandRegistry) Parse(input string) ParsedCommand {
	fields := strings.Fields(input)
	if len(fields) == 0 {
		return ParsedCommand{}
	}
	head := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), fields[0]))
	switch {
	case slices.Contains(profileWords, head):
		return ParsedCommand{Kind: CmdProfile, Arg: arg}
	case slices.Contains(databaseWords, head):
		return ParsedCommand{Kind: CmdDatabase, Arg: arg}
	}
	if len(fields) == 1 {
		if v, ok := r.Match(head); ok {
			return ParsedCommand{Kind: CmdView, View: v}
		}
	}
	return ParsedCommand{}
}
