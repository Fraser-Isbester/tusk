package config

import (
	"fmt"
	"sort"
	"strings"
)

// Extensions holds user-configurable skins, command aliases, hotkeys, and
// external plugins that can be attached at the top level or per profile.
type Extensions struct {
	Skin    string            `yaml:"skin,omitempty"`
	Aliases map[string]string `yaml:"aliases,omitempty"`
	HotKeys map[string]HotKey `yaml:"hotkeys,omitempty"`
	Plugins map[string]Plugin `yaml:"plugins,omitempty"`
}

// HotKey binds a keyboard shortcut to a tusk command (e.g. "queries", "locks").
type HotKey struct {
	ShortCut    string `yaml:"shortCut"`
	Command     string `yaml:"command"`
	Description string `yaml:"description,omitempty"`
}

// Plugin defines an external command that can be invoked from one or more TUI
// views with the selected row's safe metadata passed via TUSK_* env vars.
type Plugin struct {
	ShortCut    string   `yaml:"shortCut"`
	Description string   `yaml:"description,omitempty"`
	Scopes      []string `yaml:"scopes"`
	Command     string   `yaml:"command"`
	Args        []string `yaml:"args,omitempty"`
	Background  bool     `yaml:"background,omitempty"`
	Confirm     bool     `yaml:"confirm,omitempty"`
	Danger      bool     `yaml:"danger,omitempty"`
}

// ValidateExtensions checks aliases, hotkeys, and plugins for missing required
// fields and conflicting shortcuts.
func ValidateExtensions(ext Extensions) error {
	for alias, target := range ext.Aliases {
		a := strings.TrimSpace(alias)
		t := strings.TrimSpace(target)
		if a == "" {
			return fmt.Errorf("aliases: alias name must not be empty")
		}
		if strings.ContainsAny(a, " \t\r\n") {
			return fmt.Errorf("aliases.%s: alias name must not contain whitespace", a)
		}
		if t == "" {
			return fmt.Errorf("aliases.%s: target command must not be empty", a)
		}
	}

	seenHotKeys := make(map[string]string, len(ext.HotKeys))
	for name, hk := range ext.HotKeys {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("hotkeys: entry name must not be empty")
		}
		sc := strings.TrimSpace(hk.ShortCut)
		if sc == "" {
			return fmt.Errorf("hotkeys.%s: shortCut must not be empty", name)
		}
		if strings.TrimSpace(hk.Command) == "" {
			return fmt.Errorf("hotkeys.%s: command must not be empty", name)
		}
		norm := strings.ToLower(sc)
		if prev, dup := seenHotKeys[norm]; dup {
			return fmt.Errorf("hotkeys.%s: duplicate shortCut %q (already used by %q)", name, sc, prev)
		}
		seenHotKeys[norm] = name
	}

	seenPluginScopes := make(map[string]string)
	for name, p := range ext.Plugins {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("plugins: entry name must not be empty")
		}
		sc := strings.TrimSpace(p.ShortCut)
		if sc == "" {
			return fmt.Errorf("plugins.%s: shortCut must not be empty", name)
		}
		if strings.TrimSpace(p.Command) == "" {
			return fmt.Errorf("plugins.%s: command must not be empty", name)
		}
		if len(p.Scopes) == 0 {
			return fmt.Errorf("plugins.%s: at least one scope is required", name)
		}
		normSC := strings.ToLower(sc)
		for _, rawScope := range p.Scopes {
			scope := strings.ToLower(strings.TrimSpace(rawScope))
			if scope == "" {
				return fmt.Errorf("plugins.%s: scope must not be empty", name)
			}
			key := scope + "\x00" + normSC
			if prev, dup := seenPluginScopes[key]; dup {
				return fmt.Errorf("plugins.%s: duplicate shortCut %q in scope %q (already used by %q)", name, sc, scope, prev)
			}
			seenPluginScopes[key] = name
		}
	}

	return nil
}

// pluginEnvAllowlist maps safe row metadata keys to their exported TUSK_*
// environment variable names. Only keys in this allowlist are ever exported,
// ensuring credentials, passwords, DSNs, and raw connection strings are never
// leaked to external plugin processes.
var pluginEnvAllowlist = map[string]string{
	"pid":         "TUSK_PID",
	"query_id":    "TUSK_QUERY_ID",
	"database":    "TUSK_DATABASE",
	"user":        "TUSK_USER",
	"table":       "TUSK_TABLE",
	"schema":      "TUSK_SCHEMA",
	"index":       "TUSK_INDEX",
	"role":        "TUSK_ROLE",
	"app":         "TUSK_APP",
	"application": "TUSK_APP",
	"state":       "TUSK_STATE",
	"view":        "TUSK_VIEW",
	"profile":     "TUSK_PROFILE",
	"host":        "TUSK_HOST",
	"port":        "TUSK_PORT",
	"slot":        "TUSK_SLOT",
}

// PluginEnv converts a map of selected-row attributes into a sorted slice of
// "TUSK_<KEY>=<VALUE>" environment variables. Only safe, allowlisted keys are
// included; credentials, DSNs, URLs, and unknown keys are always dropped.
func PluginEnv(row map[string]string) []string {
	if len(row) == 0 {
		return nil
	}
	resolved := make(map[string]string, len(row))
	for k, v := range row {
		envKey, ok := pluginEnvAllowlist[strings.ToLower(strings.TrimSpace(k))]
		if !ok {
			continue
		}
		v = strings.ReplaceAll(v, "\x00", "")
		if v == "" {
			continue
		}
		resolved[envKey] = v
	}
	if len(resolved) == 0 {
		return nil
	}
	out := make([]string, 0, len(resolved))
	for k, v := range resolved {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
