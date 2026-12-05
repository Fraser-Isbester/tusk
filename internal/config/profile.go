package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
)

// String redacts secrets so a Profile formatted with %v/%+v/%s (in an error or
// log line) can never leak a password or an embedded URL credential.
func (p Profile) String() string {
	return fmt.Sprintf("Profile{host=%q port=%d user=%q database=%q service=%q url=%t password=%t password_command=%t}",
		p.Host, p.Port, p.User, p.Database, p.Service, p.URL != "", p.Password != "", len(p.PasswordCommand) > 0)
}

// GoString covers %#v, which bypasses String.
func (p Profile) GoString() string { return p.String() }

// ConnectionString returns a PostgreSQL connection string for this profile.
// If URL is set directly, it is returned as-is. Otherwise, the string is
// assembled from the individual fields using localhost/5432 defaults; when a
// service is named, only the fields the profile sets are emitted so the
// service file supplies the rest.
func (p Profile) ConnectionString() string {
	if p.URL != "" {
		return p.URL
	}
	host, port := p.Host, p.Port
	if p.Service == "" {
		if host == "" {
			host = "localhost"
		}
		if port == 0 {
			port = 5432
		}
	}
	return p.build(host, port)
}

// DSN builds a connection string against the given host and port using the
// profile's credentials, database, and sslmode (ignoring Host/Port/URL). It is
// used when a tunnel supplies the local endpoint; host and port are always
// emitted, so they win over a service's values.
func (p Profile) DSN(host string, port int) string {
	return p.build(host, port)
}

// build assembles the URL. Without a service, user/database/sslmode default to
// postgres/postgres/disable (long-standing behavior). With a service they are
// left out unless set, so the service file's values and PG* variables apply.
// An empty host or zero port is omitted.
func (p Profile) build(host string, port int) string {
	user, db, sslmode := p.User, p.Database, p.SSLMode
	if p.Service == "" {
		if user == "" {
			user = "postgres"
		}
		if db == "" {
			db = "postgres"
		}
		if sslmode == "" {
			sslmode = "disable"
		}
	}
	hostport := host
	if port != 0 {
		hostport = fmt.Sprintf("%s:%d", host, port)
	}
	// url.URL escapes userinfo and path itself; hand-built strings missed
	// ':' in the user and reserved characters in the database name.
	u := url.URL{
		Scheme: "postgres",
		Host:   hostport,
		Path:   "/" + db,
	}
	switch {
	case p.Password != "":
		u.User = url.UserPassword(user, p.Password)
	case user != "":
		u.User = url.User(user)
	}
	var q []string
	if sslmode != "" {
		q = append(q, "sslmode="+url.QueryEscape(sslmode))
	}
	if p.Service != "" {
		q = append(q, "service="+url.QueryEscape(p.Service))
	}
	u.RawQuery = strings.Join(q, "&")
	return u.String()
}

// Validate rejects profile shapes that cannot work or would be ambiguous. name
// only identifies the profile in the message.
func (p Profile) Validate(name string) error {
	fail := func(format string, a ...any) error {
		if name == "" {
			return fmt.Errorf("invalid profile: %s", fmt.Sprintf(format, a...))
		}
		return fmt.Errorf("profile %q: %s", name, fmt.Sprintf(format, a...))
	}
	if len(p.PasswordCommand) > 0 {
		if p.PasswordCommand[0] == "" {
			return fail("password_command must start with a program name")
		}
		if p.Password != "" {
			return fail("password_command and password are mutually exclusive")
		}
		if urlHasPassword(p.URL) {
			return fail("password_command and a password embedded in url are mutually exclusive")
		}
	}
	if p.PasswordCommandTimeout < 0 {
		return fail("password_command_timeout must not be negative")
	}
	if p.Service != "" && p.URL != "" {
		return fail("service and url are mutually exclusive; put service=%s in the url or drop url", p.Service)
	}
	if p.PgpassHost != "" || p.PgpassPort != 0 {
		if p.Connect == nil || p.Connect.Via == "" || p.Connect.Via == "direct" {
			return fail("pgpass_host/pgpass_port only apply to tunneled profiles (connect.via); direct profiles are matched on host/port")
		}
		if p.PgpassHost == "" {
			return fail("pgpass_port requires pgpass_host")
		}
	}
	return nil
}

// urlHasPassword reports whether a connection string carries a password, in
// URL or keyword/value form.
func urlHasPassword(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		u, err := url.Parse(s)
		if err != nil {
			// Unparseable: be conservative rather than let a password through.
			return true
		}
		if _, ok := u.User.Password(); ok {
			return true
		}
		return u.Query().Get("password") != ""
	}
	return kvPassword.MatchString(s)
}

var kvPassword = regexp.MustCompile(`(^|\s)password\s*=`)

// ErrConfigWritable is wrapped by CheckExecutableConfig's error.
var ErrConfigWritable = errors.New("config file is writable by group or others")

// CheckExecutableConfig refuses to let a profile run password_command from a
// config file other users could have modified: the file is effectively a
// script. It is a no-op on Windows (no POSIX modes) and when no file exists.
func CheckExecutableConfig() error {
	if runtime.GOOS == "windows" {
		return nil
	}
	path, err := configPath()
	if err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if mode := fi.Mode().Perm(); mode&0o022 != 0 {
		return fmt.Errorf("refusing to run password_command: %s has mode %04o (%w); run: chmod go-w %s",
			path, mode, ErrConfigWritable, path)
	}
	return nil
}
