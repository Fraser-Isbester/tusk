package connect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
)

const (
	defaultPasswordTimeout = 10 * time.Second
	// maxPasswordOutput bounds stdout; IAM tokens are ~1-2 KiB.
	maxPasswordOutput = 16 << 10
	// stderrTailBytes is how much of the command's stderr an error may carry.
	stderrTailBytes = 400
)

// passwordSource builds the per-connection password source for a profile, or
// nil when the profile leaves the password to pgx (explicit password, pgpass,
// PGPASSWORD). tunneled reports that the DSN points at a local tunnel port.
func passwordSource(profile config.Profile, tunneled bool) (db.PasswordSource, error) {
	if len(profile.PasswordCommand) > 0 {
		if err := config.CheckExecutableConfig(); err != nil {
			return nil, err
		}
		timeout := profile.PasswordCommandTimeout
		if timeout == 0 {
			timeout = defaultPasswordTimeout
		}
		argv := append([]string(nil), profile.PasswordCommand...)
		return func(ctx context.Context) (string, error) {
			// Re-checked per run: the file may have been loosened since startup.
			if err := config.CheckExecutableConfig(); err != nil {
				return "", err
			}
			return runPasswordCommand(ctx, argv, timeout)
		}, nil
	}
	// libpq gives PGPASSWORD precedence over pgpass, so an explicit
	// pgpass_host must not override it.
	if tunneled && profile.PgpassHost != "" && profile.Password == "" && os.Getenv("PGPASSWORD") == "" {
		return pgpassSource(profile), nil
	}
	return nil, nil
}

// pgpassSource looks the password up under the profile's logical host:port
// rather than the tunnel's 127.0.0.1:<port>. It asks pgx to do the lookup (on
// a DSN that differs from the real one only in host/port), so passfile
// location, wildcard matching and escaping stay pgx's. The file is re-read on
// every connection, so edits take effect without a restart.
func pgpassSource(profile config.Profile) db.PasswordSource {
	port := profile.PgpassPort
	if port == 0 {
		port = 5432
	}
	lookup := profile
	lookup.SSLMode = "disable" // no certificate files are needed to resolve a password
	dsn := lookup.DSN(profile.PgpassHost, port)
	return func(context.Context) (string, error) {
		cfg, err := pgconn.ParseConfig(dsn)
		if err != nil {
			return "", fmt.Errorf("resolving pgpass entry for %s:%d failed", profile.PgpassHost, port)
		}
		return cfg.Password, nil
	}
}

// runPasswordCommand runs argv (no shell) and returns its trimmed stdout. Errors
// name the program (not its arguments, which may hold secrets) and carry a
// sanitized stderr tail; they never include stdout.
func runPasswordCommand(ctx context.Context, argv []string, timeout time.Duration) (string, error) {
	name := filepath.Base(argv[0])
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	runCtx, stop := context.WithCancel(ctx)
	defer stop()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...) //nolint:gosec // argv is the user's own password_command; config file permissions are checked first
	stdout := &cappedBuffer{max: maxPasswordOutput, onOverflow: stop}
	stderr := &tailBuffer{max: stderrTailBytes}
	// Kill the whole process group: wrappers (aws, vault) may spawn children
	// that would otherwise keep the output pipes open past the timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	out := strings.TrimSpace(stdout.buf.String())

	switch {
	case stdout.overflow:
		return "", fmt.Errorf("password_command %q: output exceeds %d bytes", name, maxPasswordOutput)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("password_command %q: timed out after %s%s", name, timeout, stderr.suffix(out))
	case ctx.Err() != nil:
		return "", fmt.Errorf("password_command %q: %w", name, ctx.Err())
	case runErr != nil:
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return "", fmt.Errorf("password_command %q: %s%s", name, ee.ProcessState, stderr.suffix(out))
		}
		var pe *os.PathError
		if errors.As(runErr, &pe) {
			return "", fmt.Errorf("password_command %q: %w", name, pe.Err)
		}
		return "", fmt.Errorf("password_command %q: %w", name, runErr)
	case out == "":
		return "", fmt.Errorf("password_command %q: produced no output%s", name, stderr.suffix(out))
	case strings.ContainsRune(out, 0):
		return "", fmt.Errorf("password_command %q: output contains a NUL byte", name)
	}
	return out, nil
}

// cappedBuffer keeps at most max bytes and, on exceeding it, flags overflow and
// calls onOverflow (to kill the process) while still draining writes.
type cappedBuffer struct {
	buf        bytes.Buffer
	max        int
	overflow   bool
	onOverflow func()
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.overflow {
		return len(p), nil
	}
	if c.buf.Len()+len(p) > c.max {
		c.overflow = true
		c.buf.Reset() // do not retain what may be a secret
		c.onOverflow()
		return len(p), nil
	}
	return c.buf.Write(p)
}

// tailBuffer retains the last max bytes written to it.
type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

// suffix renders the stderr tail for an error message: ": <tail>" on one line,
// control characters stripped, and anything equal to the command's stdout
// (the password, should the program echo it to both) masked.
func (t *tailBuffer) suffix(secret string) string {
	s := strings.TrimSpace(strings.ToValidUTF8(string(t.b), ""))
	if s == "" {
		return ""
	}
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	return ": " + strings.Join(strings.Fields(s), " ")
}
