package model1

import (
	"regexp"
	"strings"
)

// Filter is a parsed row filter supporting case-insensitive substring matching
// (default), regular expressions (/pattern), and inverse matching (-f <expr>
// or !<expr>).
//
// A zero-value Filter matches every row. When a regex fails to compile, Err is
// populated and Match falls back to a case-insensitive substring match against
// Pattern instead of panicking.
type Filter struct {
	Raw     string
	Pattern string
	Inverse bool
	IsRegex bool
	Err     error

	re    *regexp.Regexp
	lower string
}

// ParseFilter parses a raw filter string into a Filter.
//
// Syntax:
//   - ""            : matches everything
//   - "foo"         : case-insensitive substring match
//   - "/foo|bar"    : case-insensitive regular expression match
//   - "!foo"        : inverse match (rows that do NOT match "foo")
//   - "-f foo"      : inverse match (rows that do NOT match "foo")
//   - "!/foo|bar"   : inverse regex match
//   - "-f /foo|bar" : inverse regex match
func ParseFilter(raw string) Filter {
	f := Filter{Raw: raw}
	expr := strings.TrimSpace(raw)
	if expr == "" {
		return f
	}

	switch {
	case expr == "-f":
		f.Inverse = true
		return f
	case strings.HasPrefix(expr, "-f ") || strings.HasPrefix(expr, "-f\t"):
		f.Inverse = true
		expr = strings.TrimSpace(expr[2:])
	case strings.HasPrefix(expr, "!"):
		f.Inverse = true
		expr = strings.TrimSpace(expr[1:])
	}

	if expr == "" {
		return f
	}

	if strings.HasPrefix(expr, "/") {
		f.IsRegex = true
		f.Pattern = expr[1:]
		if f.Pattern == "" {
			return f
		}
		re, err := regexp.Compile("(?i)" + f.Pattern)
		if err != nil {
			f.Err = err
			f.lower = strings.ToLower(f.Pattern)
			return f
		}
		f.re = re
		return f
	}

	f.Pattern = expr
	f.lower = strings.ToLower(expr)
	return f
}

// Empty reports whether the filter has no active pattern.
func (f Filter) Empty() bool {
	return f.Pattern == ""
}

// Invalid reports whether the filter failed to compile as a regular expression.
func (f Filter) Invalid() bool {
	return f.Err != nil
}

// Match reports whether any of fields satisfies the filter (or none of them
// when Inverse is set). An empty filter always returns true.
func (f Filter) Match(fields ...string) bool {
	if f.Empty() {
		return true
	}

	matched := false
	if f.re != nil {
		for _, field := range fields {
			if f.re.MatchString(field) {
				matched = true
				break
			}
		}
	} else {
		for _, field := range fields {
			if strings.Contains(strings.ToLower(field), f.lower) {
				matched = true
				break
			}
		}
	}

	if f.Inverse {
		return !matched
	}
	return matched
}
