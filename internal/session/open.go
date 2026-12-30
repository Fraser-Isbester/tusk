package session

import (
	"context"
	"fmt"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/connect"
	"github.com/fraser-isbester/tusk/internal/rules"
)

const (
	// DefaultConnectTimeout bounds everything Open does: the tunnel (15s on
	// its own), the pool and the first round trip.
	DefaultConnectTimeout = 25 * time.Second
	// pingTimeout bounds the validation round trip. It matches the pool's
	// 5s statement_timeout.
	pingTimeout = 5 * time.Second
)

// Spec says which server a session is for.
type Spec struct {
	// Name is the profile name; "cli" for a connection string argument.
	Name string
	// Profile is the profile to connect with.
	Profile config.Profile
	// Database, when set, replaces the profile's database: the same host,
	// tunnel and credentials, another database on that server.
	Database string
}

// InvalidProfileError reports a profile that cannot be used at all (a bad
// refresh interval, clipboard mode or rule), found before anything was dialed.
// Unlike a connection failure it is not fixed by retrying or by another
// connection, so startup exits on it instead of offering the setup screen.
type InvalidProfileError struct {
	Name string
	Err  error
}

func (e *InvalidProfileError) Error() string { return fmt.Sprintf("profile %q: %s", e.Name, e.Err) }
func (e *InvalidProfileError) Unwrap() error { return e.Err }

// Opener builds sessions. The zero value works; the fields are overrides.
type Opener struct {
	// Config supplies the top-level clipboard default. May be nil.
	Config *config.Config
	// Refresh is the --refresh override; zero defers to the profile.
	Refresh time.Duration
	// ConnectTimeout bounds one Open; zero means DefaultConnectTimeout.
	ConnectTimeout time.Duration
	// ForceReadonly is --readonly: every session opened is readonly,
	// whatever its profile says.
	ForceReadonly bool
	// Dial establishes the tunnel (if any) and returns a DSN. Specs replace
	// it; nil means connect.Open, whose connection options (such as a
	// password_command) are applied to the pool.
	Dial func(ctx context.Context, p config.Profile) (dsn string, closer func() error, err error)
}

// Open connects to the server spec names and returns a started-ready (not yet
// started) Session. Nothing is left behind on failure: a half-built session's
// pool and tunnel are closed before the error returns. ctx cancels the whole
// attempt, including a tunnel that is still coming up.
//
// Everything that can be rejected without touching the network (the refresh
// interval, the clipboard and explain modes, the profile's rules) is checked first.
func (o Opener) Open(ctx context.Context, spec Spec) (*Session, error) {
	refresh, err := config.ResolveRefreshInterval(o.Refresh, spec.Profile.RefreshInterval)
	if err != nil {
		return nil, &InvalidProfileError{Name: spec.Name, Err: err}
	}
	clip, err := config.ResolveClipboard(o.Config, spec.Profile.Clipboard)
	if err != nil {
		return nil, &InvalidProfileError{Name: spec.Name, Err: err}
	}
	// --readonly holds for the whole run: every profile switched to is
	// readonly too.
	if o.ForceReadonly {
		spec.Profile.Readonly = true
	}
	safety, err := spec.Profile.Safety()
	if err != nil {
		return nil, &InvalidProfileError{Name: spec.Name, Err: err}
	}
	explainOn, err := config.ResolveExplain(o.Config, spec.Profile.Explain)
	if err != nil {
		return nil, &InvalidProfileError{Name: spec.Name, Err: err}
	}
	compiled, err := rules.BuildRules(spec.Profile.Rules, spec.Profile.Readonly)
	if err != nil {
		return nil, &InvalidProfileError{Name: spec.Name, Err: fmt.Errorf("compiling rules: %w", err)}
	}

	timeout := o.ConnectTimeout
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		dsn         string
		closeTunnel func() error
		dbOpts      []client.Option
	)
	if o.Dial != nil {
		dsn, closeTunnel, err = o.Dial(ctx, spec.Profile)
	} else {
		var target connect.Target
		target, closeTunnel, err = connect.Open(ctx, spec.Profile)
		dsn, dbOpts = target.DSN, target.Options()
	}
	if err != nil {
		return nil, err
	}
	if closeTunnel == nil {
		closeTunnel = func() error { return nil }
	}

	dbOpts = append(dbOpts, spec.Profile.DBOptions()...)
	dbOpts = append(dbOpts, client.WithDatabase(spec.Database))
	database, err := client.New(dsn, dbOpts...)
	if err != nil {
		_ = closeTunnel()
		return nil, err
	}

	pingCtx, cancelPing := context.WithTimeout(ctx, pingTimeout)
	defer cancelPing()
	if err := database.Pool().Ping(pingCtx); err != nil {
		database.Close()
		_ = closeTunnel()
		return nil, fmt.Errorf("could not connect to %q: %w", spec.Name, err)
	}

	connUser := spec.Profile.User
	if connUser == "" {
		// A failed lookup only leaves the header's User blank.
		var user string
		if err := database.Pool().QueryRow(pingCtx, "SELECT current_user").Scan(&user); err == nil {
			connUser = user
		}
	}

	return New(Parts{
		Name:        spec.Name,
		Profile:     spec.Profile,
		Database:    database.Database(),
		ConnUser:    connUser,
		Source:      database,
		Rules:       compiled,
		Safety:      &safety,
		Refresh:     refresh,
		Clipboard:   clip,
		ExplainOff:  !explainOn,
		CloseDB:     database.Close,
		CloseTunnel: closeTunnel,
	}), nil
}
