package config

import (
	"fmt"
	"sort"
	"time"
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
	}
	return nil
}
