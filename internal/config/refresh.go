package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/clipboard"
)

const (
	// DefaultRefreshInterval applies when a profile leaves refresh_interval unset.
	DefaultRefreshInterval = 2 * time.Second
	// MinRefreshInterval is the fastest allowed polling interval. Each tick runs
	// several statements against the monitored server, so sub-second polling
	// would itself become load worth monitoring.
	MinRefreshInterval = 500 * time.Millisecond
)

// ResolveRefreshInterval picks the effective interval: a non-zero override
// (the --refresh flag) wins over the profile's value, and zero means unset at
// either level, falling back to DefaultRefreshInterval. The result is
// validated.
func ResolveRefreshInterval(override, profile time.Duration) (time.Duration, error) {
	d := profile
	source := "refresh_interval"
	if override != 0 {
		d, source = override, "--refresh"
	}
	if d == 0 {
		return DefaultRefreshInterval, nil
	}
	if d < MinRefreshInterval {
		return 0, fmt.Errorf("%s %s is below the %s minimum", source, d, MinRefreshInterval)
	}
	return d, nil
}

// validateTopLevel checks the settings that apply to every profile, so a bad
// one fails at load.
func validateTopLevel(cfg *Config) error {
	if _, err := clipboard.ParseMode(cfg.Clipboard); err != nil {
		return err
	}
	if _, err := ParseExplain(cfg.Explain); err != nil {
		return err
	}
	if err := ValidateExtensions(cfg.Extensions); err != nil {
		return err
	}
	return nil
}

// InvalidProfileError reports a profile whose own settings are bad. Unlike a
// missing profile, the setup screen cannot fix it, so callers fail on it.
type InvalidProfileError struct {
	Name string
	Err  error
}

func (e *InvalidProfileError) Error() string { return fmt.Sprintf("profile %q: %s", e.Name, e.Err) }
func (e *InvalidProfileError) Unwrap() error { return e.Err }

// validateProfile checks one profile's refresh_interval, safety, clipboard,
// explain, and extensions settings and names the profile. It runs when the
// profile is resolved, not at load, so one bad profile does not stop another
// from starting.
func validateProfile(name string, p Profile) error {
	if _, err := ResolveRefreshInterval(0, p.RefreshInterval); err != nil {
		return &InvalidProfileError{Name: name, Err: err}
	}
	if _, err := p.Safety(); err != nil {
		return &InvalidProfileError{Name: name, Err: err}
	}
	if _, err := clipboard.ParseMode(p.Clipboard); err != nil {
		return &InvalidProfileError{Name: name, Err: err}
	}
	if _, err := ParseExplain(p.Explain); err != nil {
		return &InvalidProfileError{Name: name, Err: err}
	}
	if err := ValidateExtensions(p.Extensions); err != nil {
		return &InvalidProfileError{Name: name, Err: err}
	}
	return nil
}

// ResolveClipboard picks the effective clipboard mode: the profile's value,
// else the top-level one, else auto. profile is the raw profile value, which
// is empty for a connection given on the command line.
func ResolveClipboard(cfg *Config, profile string) (clipboard.Mode, error) {
	raw := profile
	if strings.TrimSpace(raw) == "" && cfg != nil {
		raw = cfg.Clipboard
	}
	return clipboard.ParseMode(raw)
}

// ParseExplain reads the explain setting: "" and "on" enable EXPLAIN from the
// list views, "off" disables it.
func ParseExplain(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid explain %q: want on or off", s)
}

// ResolveExplain reports whether EXPLAIN is enabled: the profile's value, else
// the top-level one, else on. profile is the raw profile value, which is empty
// for a connection given on the command line.
func ResolveExplain(cfg *Config, profile string) (bool, error) {
	raw := profile
	if strings.TrimSpace(raw) == "" && cfg != nil {
		raw = cfg.Explain
	}
	return ParseExplain(raw)
}

// ResolveSkin picks the effective skin name or path: the profile's value, else
// the top-level one, else empty (meaning the default skin).
func ResolveSkin(cfg *Config, profileSkin string) string {
	if s := strings.TrimSpace(profileSkin); s != "" {
		return s
	}
	if cfg != nil {
		return strings.TrimSpace(cfg.Skin)
	}
	return ""
}

// ResolveAliases merges top-level and profile-level command aliases, with
// profile aliases taking precedence over top-level ones.
func ResolveAliases(cfg *Config, p Profile) map[string]string {
	var out map[string]string
	if cfg != nil && len(cfg.Aliases) > 0 {
		out = make(map[string]string, len(cfg.Aliases)+len(p.Aliases))
		for k, v := range cfg.Aliases {
			out[k] = v
		}
	}
	if len(p.Aliases) > 0 {
		if out == nil {
			out = make(map[string]string, len(p.Aliases))
		}
		for k, v := range p.Aliases {
			out[k] = v
		}
	}
	return out
}
