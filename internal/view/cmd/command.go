// Package cmd is the colon-command line: the words that can follow ":" in the
// command bar, the view or switch each one stands for, and how a typed line is
// matched to one. It names views and knows nothing else about them, so the view
// package depends on it and never the other way round.
package cmd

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

// Registry holds all registered colon-commands.
type Registry struct {
	commands    []Command
	userAliases map[string]string
}

// NewRegistry creates a Registry populated with the MVP commands.
func NewRegistry() *Registry {
	return &Registry{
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

// Commands returns a copy of the built-in commands. It is there for the code
// that registers the views to check that every command names one of them,
// which this package can not see for itself.
func (r *Registry) Commands() []Command {
	return slices.Clone(r.commands)
}

// SetAliases replaces the user-configured command aliases (alias -> target
// command or view name). Keys and values are normalized to lowercase.
func (r *Registry) SetAliases(aliases map[string]string) {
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
func (r *Registry) Match(input string) (string, bool) {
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
		if MatchesPrefix(cmd.Name, input) {
			matched = cmd
			matchCount++
			continue
		}
		for _, alias := range cmd.Aliases {
			if MatchesPrefix(alias, input) {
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
			if MatchesPrefix(cmd.Name, input) {
				seen[cmd.ViewName] = struct{}{}
			}
			for _, alias := range cmd.Aliases {
				if MatchesPrefix(alias, input) {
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

// MatchesPrefix returns true if candidate starts with prefix (case-insensitive).
// It is exported for what follows a command word: the App abbreviates a profile
// or database name by the same rule as the word itself.
func MatchesPrefix(candidate, prefix string) bool {
	return len(candidate) >= len(prefix) && strings.EqualFold(candidate[:len(prefix)], prefix)
}

// Kind says what a parsed command does.
type Kind int

const (
	// KindNone is input that names nothing.
	KindNone Kind = iota
	// KindView opens a view.
	KindView
	// KindProfile is :profile / :ctx: pick or switch the profile.
	KindProfile
	// KindDatabase is :db / :database: pick or switch the database.
	KindDatabase
)

// Parsed is a command line understood.
type Parsed struct {
	Kind Kind
	// View is the view name for KindView.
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
func (r *Registry) Parse(input string) Parsed {
	fields := strings.Fields(input)
	if len(fields) == 0 {
		return Parsed{}
	}
	head := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), fields[0]))
	switch {
	case slices.Contains(profileWords, head):
		return Parsed{Kind: KindProfile, Arg: arg}
	case slices.Contains(databaseWords, head):
		return Parsed{Kind: KindDatabase, Arg: arg}
	}
	if len(fields) == 1 {
		if v, ok := r.Match(head); ok {
			return Parsed{Kind: KindView, View: v}
		}
	}
	return Parsed{}
}
