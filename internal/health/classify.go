package health

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// Kind is the category an error was classified into.
type Kind int

const (
	// KindOther is anything not recognized; its Message is the raw error.
	KindOther Kind = iota
	// KindPermission is a missing privilege (SQLSTATE 42501).
	KindPermission
	// KindConnection is a refused, dropped, closed or unresolvable connection.
	KindConnection
	// KindTimeout is a context deadline, network timeout or canceled statement.
	KindTimeout
	// KindAuth is a rejected login (SQLSTATE class 28).
	KindAuth
	// KindExtension is a missing or unloaded extension reported by the db layer.
	KindExtension
	// KindSyntax is text the server could not parse (SQLSTATE class 42, 42601).
	KindSyntax
	// KindMissing is an object, column, function or schema that does not exist
	// for the role and search_path in use.
	KindMissing
	// KindParameter is a statement with parameters whose types or values the
	// server cannot determine.
	KindParameter
	// KindReadOnly is a write refused by a read-only transaction.
	KindReadOnly
)

func (k Kind) String() string {
	switch k {
	case KindPermission:
		return "permission"
	case KindConnection:
		return "connection"
	case KindTimeout:
		return "timeout"
	case KindAuth:
		return "auth"
	case KindExtension:
		return "extension"
	case KindSyntax:
		return "syntax"
	case KindMissing:
		return "missing"
	case KindParameter:
		return "parameter"
	case KindReadOnly:
		return "read-only"
	default:
		return "other"
	}
}

// Connectivity reports whether the kind says the server could not be reached,
// as opposed to a query that was refused or failed on a healthy connection.
func (k Kind) Connectivity() bool { return k == KindConnection || k == KindTimeout }

// Problem is an error turned into something a person can act on.
type Problem struct {
	Kind Kind
	// Message is one line, safe to show: classified problems carry fixed
	// hint text, unknown ones the redacted, truncated raw error.
	Message string
}

// MaxRawLen bounds how much of an unrecognized error is shown.
const MaxRawLen = 120

// ExtensionError is what the db layer returns when a query needs an extension
// that is not installed or not loaded. Classify recognizes it through the
// Extension method, so the client package need not import this one.
type ExtensionError interface {
	error
	Extension() string
}

// Classify maps err to a Problem. It inspects error types and SQLSTATE codes,
// never message text, which Postgres translates and rewords between versions.
// A nil err yields the zero Problem.
func Classify(err error) Problem {
	if err == nil {
		return Problem{}
	}

	var ext ExtensionError
	if errors.As(err, &ext) {
		name := ext.Extension()
		return Problem{KindExtension, name + " is not available: add it to shared_preload_libraries and run CREATE EXTENSION " + name}
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if p, ok := classifyCode(pgErr.Code); ok {
			return p
		}
	}

	switch {
	case isTimeout(err):
		return Problem{KindTimeout, "timed out: the server is slow or unreachable (retrying)"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return Problem{KindConnection, "connection refused: is the server up? (retrying)"}
	case isConnectionError(err):
		return Problem{KindConnection, "connection lost: server unreachable or restarted (retrying)"}
	}
	return Problem{KindOther, Sanitize(err.Error(), MaxRawLen)}
}

func classifyCode(code string) (Problem, bool) {
	switch {
	case code == "42501":
		return Problem{KindPermission, "permission denied: grant pg_monitor or pg_read_all_stats to this role"}, true
	case strings.HasPrefix(code, "28"):
		return Problem{KindAuth, "authentication failed: check the profile's credentials"}, true
	case code == "57014":
		return Problem{KindTimeout, "query canceled (statement_timeout): the server is slow or overloaded"}, true
	case strings.HasPrefix(code, "08"), // connection_exception
		code == "57P01", code == "57P02", code == "57P03", // admin shutdown, crash shutdown, cannot connect now
		code == "53300": // too_many_connections
		return Problem{KindConnection, "connection lost: server unreachable or restarting (retrying)"}, true
	}
	return Problem{}, false
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) ||
		pgconn.Timeout(err) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}

func isConnectionError(err error) bool {
	var (
		connectErr *pgconn.ConnectError
		opErr      *net.OpError
		dnsErr     *net.DNSError
	)
	return errors.As(err, &connectErr) ||
		errors.As(err, &opErr) ||
		errors.As(err, &dnsErr) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, pgconn.ErrConnClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE)
}

var (
	// password=secret or password='quoted secret', as in libpq DSNs.
	reKeywordPassword = regexp.MustCompile(`(?i)(password\s*=\s*)('(?:[^'\\]|\\.)*'|\S+)`)
	// scheme://user:secret@host
	reURLPassword = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^:/@\s]*):[^@\s]*@`)
)

// Redact masks passwords in DSN-shaped text. pgx already omits them from its
// own errors; this is defense in depth for anything that echoes a DSN.
func Redact(s string) string {
	s = reKeywordPassword.ReplaceAllString(s, "${1}***")
	return reURLPassword.ReplaceAllString(s, "${1}:***@")
}

// Sanitize makes s safe for one line of UI: credentials redacted, whitespace
// and newlines collapsed, truncated to max runes with an ellipsis.
func Sanitize(s string, max int) string {
	s = strings.Join(strings.Fields(Redact(s)), " ")
	if max > 0 && utf8.RuneCountInString(s) > max {
		r := []rune(s)
		if max <= 3 {
			return string(r[:max])
		}
		return string(r[:max-3]) + "..."
	}
	return s
}
