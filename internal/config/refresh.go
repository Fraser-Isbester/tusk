package config

import (
	"fmt"
	"sort"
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

// validateProfiles checks every profile, in name order so the reported error
// is stable, and names the offending profile: its refresh_interval, and its
// safety settings, so a bad protect: block fails at load rather than at the
// first action.
func validateProfiles(cfg *Config) error {
	if _, err := clipboard.ParseMode(cfg.Clipboard); err != nil {
		return err
	}
	if _, err := ParseExplain(cfg.Explain); err != nil {
		return err
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, err := ResolveRefreshInterval(0, cfg.Profiles[name].RefreshInterval); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
		if _, err := cfg.Profiles[name].Safety(); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
		if _, err := clipboard.ParseMode(cfg.Profiles[name].Clipboard); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
		if _, err := ParseExplain(cfg.Profiles[name].Explain); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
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
