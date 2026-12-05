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
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
)

const (
	defaultPasswordTimeout = 10 * time.Second
	// maxPasswordOutput bounds stdout; IAM tokens are ~1-2 KiB.
	maxPasswordOutput = 16 << 10
	// failureBackoff is how long a failed run is replayed instead of
	// respawning the command on every pool Acquire.
	failureBackoff = 5 * time.Second
)

// passwordSource builds the per-connection password source for a profile, or
// nil when the profile leaves the password to pgx (explicit password, pgpass,
// PGPASSWORD). tunneled reports that the DSN points at a local tunnel port.
// The config file's trust (it supplies the argv) is checked once, in
// config.Load.
func passwordSource(profile config.Profile, tunneled bool) db.PasswordSource {
	if len(profile.PasswordCommand) > 0 {
		timeout := profile.PasswordCommandTimeout
		if timeout == 0 {
			timeout = defaultPasswordTimeout
		}
		s := &commandSource{
			argv:    append([]string(nil), profile.PasswordCommand...),
			timeout: timeout,
			backoff: failureBackoff,
			now:     time.Now,
		}
		return s.password
	}
	// libpq gives PGPASSWORD precedence over pgpass, so an explicit
	// pgpass_host must not override it.
	if tunneled && profile.PgpassHost != "" && profile.Password == "" && os.Getenv("PGPASSWORD") == "" {
		return pgpassSource(profile)
	}
	return nil
}

// pgpassSource looks the password up under the profile's logical host:port
// rather than the tunnel's 127.0.0.1:<port>. It asks pgx to do the lookup (on
// a DSN that differs from the real one only in host/port), so passfile
// location, wildcard matching and escaping stay pgx's. The file is re-read on
// every connection, so edits take effect without a restart. Finding nothing is
// an error: the profile named an entry, and silently falling back to the
// tunnel's 127.0.0.1 lookup would hide a typo.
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
		if cfg.Password == "" {
			return "", fmt.Errorf("no pgpass entry matches %s:%d:%s:%s (from pgpass_host/pgpass_port); check ~/.pgpass or $PGPASSFILE",
				profile.PgpassHost, port, cfg.Database, cfg.User)
		}
		return cfg.Password, nil
	}
}

// commandSource runs a password_command for the pool. Concurrent callers share
// one run, and a failure is replayed for a short backoff so a broken command
// is not respawned on every Acquire. Successful passwords are never cached
// beyond the shared call: the next dial re-runs the command, which is what
// makes token rotation work.
type commandSource struct {
	argv    []string
	timeout time.Duration
	backoff time.Duration
	now     func() time.Time

	mu       sync.Mutex
	inflight *call
	lastErr  error
	failedAt time.Time
}

type call struct {
	done chan struct{}
	pw   string
	err  error
}

func (s *commandSource) password(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.lastErr != nil && s.now().Sub(s.failedAt) < s.backoff {
		err := s.lastErr
		s.mu.Unlock()
		return "", err
	}
	c := s.inflight
	if c == nil {
		c = &call{done: make(chan struct{})}
		s.inflight = c
		// Detached from the leader's context: followers share the result, so
		// one caller giving up must not fail the rest. The command has its
		// own timeout.
		go s.run(context.WithoutCancel(ctx), c)
	}
	s.mu.Unlock()

	select {
	case <-c.done:
		return c.pw, c.err
	case <-ctx.Done():
		return "", fmt.Errorf("password_command %q: %w", filepath.Base(s.argv[0]), ctx.Err())
	}
}

func (s *commandSource) run(ctx context.Context, c *call) {
	pw, err := runPasswordCommand(ctx, s.argv, s.timeout)
	s.mu.Lock()
	c.pw, c.err = pw, err
	s.inflight = nil
	if err != nil {
		s.lastErr, s.failedAt = err, s.now()
	} else {
		s.lastErr = nil
	}
	s.mu.Unlock()
	close(c.done)
}

// runPasswordCommand runs argv (no shell) and returns the first line of its
// stdout. Errors carry only the program's base name and what happened (exit
// status, timeout, no output), never the command's stdout or stderr, which may
// contain secrets. stderr is discarded.
func runPasswordCommand(parent context.Context, argv []string, timeout time.Duration) (string, error) {
	name := filepath.Base(argv[0])
	hint := "; run it by hand to see why"
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	runCtx, stop := context.WithCancel(ctx)
	defer stop()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...) //nolint:gosec // argv is the user's own password_command from a config file whose ownership and mode config.Load verified
	// Kill the whole process group: wrappers (aws, vault) may spawn children
	// that would otherwise keep the output pipes open past the timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	stdout := &cappedBuffer{max: maxPasswordOutput, onOverflow: stop}
	cmd.Stdout = stdout

	runErr := cmd.Run()
	// A grandchild that inherited stdout can outlive a command that exited 0;
	// the output is complete, so accept it.
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil
	}

	switch {
	case stdout.overflow:
		return "", fmt.Errorf("password_command %q: output exceeds %d bytes%s", name, maxPasswordOutput, hint)
	case parent.Err() != nil:
		return "", fmt.Errorf("password_command %q: interrupted by the caller's context: %w", name, parent.Err())
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("password_command %q: timed out after %s (password_command_timeout)%s", name, timeout, hint)
	case runErr != nil:
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			if code := ee.ExitCode(); code >= 0 {
				return "", fmt.Errorf("password_command %q: exited with status %d%s", name, code, hint)
			}
			return "", fmt.Errorf("password_command %q: terminated by a signal%s", name, hint)
		}
		var pe *os.PathError
		if errors.As(runErr, &pe) {
			return "", fmt.Errorf("password_command %q: %w", name, pe.Err)
		}
		return "", fmt.Errorf("password_command %q: %w", name, runErr)
	}

	line, _, _ := strings.Cut(stdout.buf.String(), "\n")
	line = strings.TrimRight(line, "\r")
	switch {
	case line == "":
		return "", fmt.Errorf("password_command %q: first line of output is empty%s", name, hint)
	case strings.ContainsRune(line, 0):
		return "", fmt.Errorf("password_command %q: output contains a NUL byte%s", name, hint)
	}
	return line, nil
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
