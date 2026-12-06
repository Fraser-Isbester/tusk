// Package sqlscan is a small lexical scanner for PostgreSQL statement text.
//
// It exists so that tusk can make decisions about SQL it did not write (how
// many statements are in this text? does it use $1 placeholders? is it cut
// off?) without a regular expression over raw text, which gets quoted strings,
// comments and dollar quoting wrong. It does not parse SQL. It knows exactly
// the lexical structure that decides where a statement ends:
//
//   - '...' strings with ” as the escape; E'...' strings also treat a
//     backslash as an escape (and so do plain strings when the server has
//     standard_conforming_strings off, see Options)
//   - "..." quoted identifiers with "" as the escape
//   - $tag$...$tag$ and $$...$$ dollar quoting
//   - -- line comments, which end at \n or \r, and /* */ block comments,
//     which nest
//   - $n placeholders, which are not dollar quotes and not part of an
//     identifier such as a$1
//
// A semicolon outside all of those ends a statement.
package sqlscan

import (
	"sort"
	"strings"
)

// Options describes the server the text was written for.
type Options struct {
	// BackslashEscapes is true when standard_conforming_strings is off: a
	// backslash then escapes the next character in ordinary '...' strings too.
	BackslashEscapes bool
}

// Span is a half-open byte range of the scanned text.
type Span struct{ Start, End int }

// Result is what Scan found.
type Result struct {
	// Statements are the non-empty statements, in order. Each runs from its
	// first token to its last, without the terminating semicolon and without
	// the comments and whitespace around it.
	Statements []Span
	// Params are the distinct placeholder numbers ($1 is 1), ascending.
	Params []int
	// Clean is false when the text ends inside a string, quoted identifier,
	// dollar quote or comment, or with an unclosed parenthesis: the ways
	// a statement that was cut off ends.
	Clean bool
	// First is the first word of the first statement, lower case: "select",
	// "with", ... It is "(" when the statement starts with a parenthesis and
	// "" when there is no statement or it starts with something that is not
	// a word.
	First string
}

// HasParams reports whether the text uses $n placeholders.
func (r Result) HasParams() bool { return len(r.Params) > 0 }

// Scan scans sql.
func Scan(sql string, opts Options) Result {
	s := scanner{sql: sql, opts: opts, clean: true}
	s.run()
	return s.result()
}

type scanner struct {
	sql   string
	opts  Options
	pos   int
	clean bool

	depth      int // open parentheses
	stmtStart  int
	stmtEnd    int
	stmtActive bool // the current statement has a token
	spans      []Span
	params     map[int]struct{}
	first      string
	firstDone  bool
}

func (s *scanner) result() Result {
	r := Result{Statements: s.spans, Clean: s.clean && s.depth == 0, First: s.first}
	for n := range s.params {
		r.Params = append(r.Params, n)
	}
	sort.Ints(r.Params)
	return r
}

// token records that the byte range [start, end) is part of a statement.
func (s *scanner) token(start, end int) {
	if !s.stmtActive {
		s.stmtActive = true
		s.stmtStart = start
	}
	s.stmtEnd = end
}

func (s *scanner) endStatement() {
	if s.stmtActive {
		s.spans = append(s.spans, Span{s.stmtStart, s.stmtEnd})
	}
	s.stmtActive = false
}

func (s *scanner) run() {
	n := len(s.sql)
	for s.pos < n {
		c := s.sql[s.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			s.pos++
		case c == '-' && s.peek(1) == '-':
			s.lineComment()
		case c == '/' && s.peek(1) == '*':
			s.blockComment()
		case c == ';':
			s.pos++
			s.endStatement()
		case c == '\'':
			start := s.pos
			s.quoted('\'', s.opts.BackslashEscapes)
			s.token(start, s.pos)
			s.noteFirst("")
		case c == '"':
			start := s.pos
			s.quoted('"', false)
			s.token(start, s.pos)
			s.noteFirst("")
		case c == '$':
			s.dollar()
		case isIdentStart(c):
			s.word()
		case c == '(':
			s.depth++
			s.token(s.pos, s.pos+1)
			s.noteFirst("(")
			s.pos++
		case c == ')':
			if s.depth > 0 {
				s.depth--
			}
			s.token(s.pos, s.pos+1)
			s.noteFirst("")
			s.pos++
		default:
			s.token(s.pos, s.pos+1)
			s.noteFirst("")
			s.pos++
		}
	}
	s.endStatement()
}

func (s *scanner) peek(off int) byte {
	if s.pos+off < len(s.sql) {
		return s.sql[s.pos+off]
	}
	return 0
}

// noteFirst records the first token of the text: its lower-cased word, "(" for
// a parenthesis, or "" for anything else. Only the first call counts.
func (s *scanner) noteFirst(w string) {
	if !s.firstDone {
		s.first = w
		s.firstDone = true
	}
}

// lineComment skips a -- comment. The server ends it at the first '\n' or
// '\r' (its lexer's non_newline class is [^\n\r]), so a lone carriage return
// ends a comment too. Ending only at '\n' would hide a statement after a '\r'
// inside what looked like a comment.
func (s *scanner) lineComment() {
	for s.pos < len(s.sql) && s.sql[s.pos] != '\n' && s.sql[s.pos] != '\r' {
		s.pos++
	}
	// A line comment that ends the text without a newline is complete.
}

// blockComment skips a /* */ comment, which nests. An unterminated one marks
// the text as cut off.
func (s *scanner) blockComment() {
	depth := 0
	for s.pos < len(s.sql) {
		switch {
		case s.sql[s.pos] == '/' && s.peek(1) == '*':
			depth++
			s.pos += 2
		case s.sql[s.pos] == '*' && s.peek(1) == '/':
			depth--
			s.pos += 2
			if depth == 0 {
				return
			}
		default:
			s.pos++
		}
	}
	s.clean = false
}

// quoted skips a string or quoted identifier that starts at the quote byte q.
// Doubling q escapes it. With backslash true a backslash escapes the next byte.
func (s *scanner) quoted(q byte, backslash bool) {
	s.pos++ // opening quote
	for s.pos < len(s.sql) {
		c := s.sql[s.pos]
		switch {
		case backslash && c == '\\':
			s.pos += 2
		case c == q && s.peek(1) == q:
			s.pos += 2
		case c == q:
			s.pos++
			return
		default:
			s.pos++
		}
	}
	if s.pos > len(s.sql) {
		s.pos = len(s.sql)
	}
	s.clean = false
}

// word scans an identifier or keyword, including the prefixed string forms
// E'..', U&'..', B'..', X'..' and N'..'. '$' is part of an identifier after
// its first character, so a$1 is one word and no placeholder.
func (s *scanner) word() {
	start := s.pos
	for s.pos < len(s.sql) && isIdentPart(s.sql[s.pos]) {
		s.pos++
	}
	w := s.sql[start:s.pos]
	lw := strings.ToLower(w)
	switch {
	case s.peek(0) == '\'' && (lw == "e" || lw == "b" || lw == "x" || lw == "n"):
		s.quoted('\'', lw == "e" || s.opts.BackslashEscapes)
	case s.peek(0) == '&' && lw == "u" && (s.peek(1) == '\'' || s.peek(1) == '"'):
		q := s.peek(1)
		s.pos += 1 // '&'
		s.quoted(q, q == '\'' && s.opts.BackslashEscapes)
	default:
		s.token(start, s.pos)
		s.noteFirst(lw)
		return
	}
	s.token(start, s.pos)
	s.noteFirst("")
}

// dollar handles a '$' at the start of a token: a placeholder, a dollar quote,
// or a stray character.
func (s *scanner) dollar() {
	start := s.pos
	// $n placeholder.
	if i := s.pos + 1; i < len(s.sql) && isDigit(s.sql[i]) {
		j := i
		n := 0
		for j < len(s.sql) && isDigit(s.sql[j]) {
			if n < 1<<20 {
				n = n*10 + int(s.sql[j]-'0')
			}
			j++
		}
		if s.params == nil {
			s.params = map[int]struct{}{}
		}
		s.params[n] = struct{}{}
		s.pos = j
		s.token(start, s.pos)
		s.noteFirst("")
		return
	}
	// $tag$ ... $tag$, with an empty tag allowed.
	if end, ok := s.dollarTag(); ok {
		tag := s.sql[start : end+1] // "$tag$"
		s.pos = end + 1
		if i := strings.Index(s.sql[s.pos:], tag); i >= 0 {
			s.pos += i + len(tag)
		} else {
			s.pos = len(s.sql)
			s.clean = false
		}
		s.token(start, s.pos)
		s.noteFirst("")
		return
	}
	s.pos++
	s.token(start, s.pos)
	s.noteFirst("")
}

// dollarTag returns the index of the closing '$' of a $tag$ opener at pos.
func (s *scanner) dollarTag() (int, bool) {
	i := s.pos + 1
	if i < len(s.sql) && s.sql[i] == '$' {
		return i, true
	}
	if i >= len(s.sql) || !isIdentStart(s.sql[i]) || s.sql[i] == '$' {
		return 0, false
	}
	for i < len(s.sql) && isIdentPart(s.sql[i]) && s.sql[i] != '$' {
		i++
	}
	if i < len(s.sql) && s.sql[i] == '$' {
		return i, true
	}
	return 0, false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isIdentPart(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }
