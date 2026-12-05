// Package connect turns a connection profile into a reachable PostgreSQL DSN.
//
// Tusk is a dev tool and the databases worth watching usually live inside a VPC
// with no public endpoint. A profile's connect block declares how to reach it —
// directly, or by having tusk establish a tunnel first (a kubectl port-forward
// into a cluster, or an arbitrary command such as an SSH tunnel or the Cloud SQL
// Auth Proxy). Open establishes the tunnel, returns a DSN pointing at the local
// endpoint, and hands back a closer that tears the tunnel down on exit.
//
// The package has no TUI dependency so both the tusk TUI and the tuskd daemon
// use it.
package connect

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db"
)

// establishTimeout bounds how long we wait for a tunnel's local port to start
// accepting connections before giving up.
const establishTimeout = 15 * time.Second

// Target is everything db.New needs to open a pool for a profile: a DSN that is
// reachable from localhost and, when the profile's password does not live in
// the DSN, the source that supplies it for each new connection.
type Target struct {
	DSN      string
	Password db.PasswordSource // nil: the DSN (and pgx's pgpass/PGPASSWORD lookup) decides
}

// Options returns the db.New options that carry the password source.
func (t Target) Options() []db.Option {
	if t.Password == nil {
		return nil
	}
	return []db.Option{db.WithPasswordSource(t.Password)}
}

// String redacts the DSN, which may embed a password.
func (t Target) String() string { return "connect.Target{redacted}" }

// GoString covers %#v.
func (t Target) GoString() string { return t.String() }

// Open resolves profile into a Target reachable from localhost, starting a
// tunnel first when the profile's connect method requires one. The returned
// closer must be called when the connection is no longer needed; for the direct
// method it is a no-op.
func Open(ctx context.Context, profile config.Profile) (Target, func() error, error) {
	if err := profile.Validate(""); err != nil {
		return Target{}, nil, err
	}
	method := "direct"
	if profile.Connect != nil && profile.Connect.Via != "" {
		method = profile.Connect.Via
	}

	var (
		dsn    string
		closer = noopCloser
		err    error
	)
	switch method {
	case "direct":
		dsn = profile.ConnectionString()
	case "kube-port-forward":
		dsn, closer, err = openKubePortForward(ctx, profile)
	case "exec":
		dsn, closer, err = openExec(ctx, profile)
	default:
		return Target{}, nil, fmt.Errorf("unknown connect method %q (want direct, kube-port-forward, or exec)", method)
	}
	if err != nil {
		return Target{}, nil, err
	}

	src, err := passwordSource(profile, method != "direct")
	if err != nil {
		_ = closer()
		return Target{}, nil, err
	}
	return Target{DSN: dsn, Password: src}, closer, nil
}

func noopCloser() error { return nil }

// freePort asks the OS for an unused TCP port by binding to :0 and releasing it.
// There is an inherent race between release and reuse, but it is the standard
// approach and the window is tiny for a short-lived local forward.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	if cerr := l.Close(); cerr != nil {
		return 0, cerr
	}
	return port, nil
}

// waitForPort blocks until a TCP connection to addr succeeds or the deadline
// passes. It also aborts if ctx is canceled or dead reports the tunnel process
// exited early (returning that as the error, so callers surface why).
func waitForPort(ctx context.Context, addr string, timeout time.Duration, dead <-chan error) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case derr := <-dead:
			if derr != nil {
				return fmt.Errorf("tunnel process exited: %w", derr)
			}
			return fmt.Errorf("tunnel process exited before %s became reachable", addr)
		case <-ticker.C:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", timeout, addr)
		}
	}
}
