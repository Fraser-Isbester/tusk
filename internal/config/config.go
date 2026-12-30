package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// Config holds all configuration profiles for Tusk.
type Config struct {
	Profiles       map[string]Profile `yaml:"profiles"`
	DefaultProfile string             `yaml:"default_profile"`
	// Clipboard is the default for profiles that do not set their own:
	// auto, osc52, native or off.
	Clipboard string `yaml:"clipboard,omitempty"`
	// Explain is the default for profiles that do not set their own: on
	// (the default) or off. Off removes the e key's EXPLAIN.
	Explain    string `yaml:"explain,omitempty"`
	Extensions `yaml:",inline"`
}

// Profile represents a single PostgreSQL connection profile. Optional fields
// use omitempty so profiles written back to disk (by the setup screen) stay
// clean and don't bake in defaults.
type Profile struct {
	Host     string `yaml:"host,omitempty"`
	Port     int    `yaml:"port,omitempty"`
	User     string `yaml:"user,omitempty"`
	Password string `yaml:"password,omitempty"`
	Database string `yaml:"database,omitempty"`
	SSLMode  string `yaml:"sslmode,omitempty"`
	URL      string `yaml:"url,omitempty"`
	// Service names a pg_service.conf entry (resolved by pgx via PGSERVICEFILE
	// or ~/.pg_service.conf). Fields set on the profile override it.
	Service string `yaml:"service,omitempty"`
	// PasswordCommand is an argv (no shell) whose trimmed stdout is the
	// password. It runs for every new physical connection.
	PasswordCommand        []string      `yaml:"password_command,omitempty"`
	PasswordCommandTimeout time.Duration `yaml:"password_command_timeout,omitempty"` // default 10s
	// PgpassHost/PgpassPort name the ~/.pgpass entry to use when a tunnel makes
	// the real host unreachable by its own name (the connection goes to
	// 127.0.0.1:<local_port>, which no pgpass line matches).
	PgpassHost string `yaml:"pgpass_host,omitempty"`
	PgpassPort int    `yaml:"pgpass_port,omitempty"` // default 5432
	Readonly   bool   `yaml:"readonly,omitempty"`
	// ConfirmKills asks before every cancel and terminate from the TUI. A
	// pointer tells an absent value (default: true) from an explicit false.
	ConfirmKills    *bool              `yaml:"confirm_kills,omitempty"`
	Color           string             `yaml:"color,omitempty"`
	RefreshInterval time.Duration      `yaml:"refresh_interval,omitempty"`
	Clipboard       string             `yaml:"clipboard,omitempty"` // auto | osc52 | native | off; overrides the top-level value
	Explain         string             `yaml:"explain,omitempty"`   // on | off; overrides the top-level value
	Connect         *ConnectConfig     `yaml:"connect,omitempty"`
	Rules           []rules.RuleConfig `yaml:"rules,omitempty"`
	// Notifiers are delivered by tuskd only; the TUI loads and preserves them.
	// They are validated where they are used (notify.NewPlan), so a notifier
	// whose webhook env var is unset in the TUI's environment does not stop
	// tusk from starting.
	Notifiers map[string]notify.Config `yaml:"notifiers,omitempty"`
	// Blast-radius limits for automatic and manual actions. Pointers tell an
	// absent value (default) from an explicit zero.
	Protect             *rules.ProtectConfig `yaml:"protect,omitempty"`
	MaxActionsPerTick   *int                 `yaml:"max_actions_per_tick,omitempty"`
	MaxActionsPerMinute *int                 `yaml:"max_actions_per_minute,omitempty"`
	Extensions          `yaml:",inline"`
}

// ConfirmKillsEnabled reports whether cancel and terminate ask for
// confirmation first. It is true unless the profile sets confirm_kills: false.
func (p Profile) ConfirmKillsEnabled() bool { return p.ConfirmKills == nil || *p.ConfirmKills }

// Safety resolves the profile's protect: block and action caps, applying
// defaults for whatever is unset.
func (p Profile) Safety() (rules.Safety, error) {
	return rules.NewSafety(p.Protect, p.MaxActionsPerTick, p.MaxActionsPerMinute)
}

// DBOptions are the options client.New must get for this profile. A readonly
// profile gets a DB that refuses cancel and terminate by any path.
func (p Profile) DBOptions() []client.Option {
	if p.Readonly {
		return []client.Option{client.WithReadOnly()}
	}
	return nil
}

// ConnectConfig describes how tusk should reach a database that isn't directly
// accessible — e.g. a kubectl port-forward into a VPC. When Via is empty or
// "direct", the profile's URL/fields are used as-is. For tunnel methods
// (kube-port-forward, exec) the profile supplies credentials and database name
// while the tunnel supplies the local host:port.
type ConnectConfig struct {
	Via        string   `yaml:"via,omitempty"`         // "" | direct | kube-port-forward | exec
	Context    string   `yaml:"context,omitempty"`     // kube: kubeconfig context
	Namespace  string   `yaml:"namespace,omitempty"`   // kube: namespace
	Target     string   `yaml:"target,omitempty"`      // kube: svc/pod/deploy/statefulset
	RemotePort int      `yaml:"remote_port,omitempty"` // kube: remote port (default 5432)
	LocalPort  int      `yaml:"local_port,omitempty"`  // 0 = auto-pick a free port
	Command    []string `yaml:"command,omitempty"`     // exec: argv, {local_port} substituted
}

// EnvConfig is the environment variable that overrides the config file path.
const EnvConfig = "TUSK_CONFIG"

// pathOverride is set from the --config flag by SetPath.
var pathOverride string

// SetPath sets the config file path from the --config flag. It takes
// precedence over TUSK_CONFIG, which takes precedence over the default
// ~/.config/tusk/config.yaml. An empty path leaves the override unset.
// Load, SaveProfile and SaveProfileRules all use the resolved path.
func SetPath(path string) { pathOverride = path }

// explicitPath returns the path chosen by --config or TUSK_CONFIG, if any.
func explicitPath() string {
	if pathOverride != "" {
		return pathOverride
	}
	return os.Getenv(EnvConfig)
}

// configPath resolves the config file path: --config flag, then TUSK_CONFIG,
// then ~/.config/tusk/config.yaml.
func configPath() (string, error) {
	if p := explicitPath(); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determining home directory: %w", err)
	}
	return filepath.Join(home, ".config", "tusk", "config.yaml"), nil
}

// Load reads the Tusk configuration. It tries, in order:
//  1. the --config flag (see SetPath), else TUSK_CONFIG, else
//     ~/.config/tusk/config.yaml
//  2. DATABASE_URL environment variable
//  3. PG* environment variables (PGHOST, PGPORT, PGUSER, PGPASSWORD, PGDATABASE)
//  4. Sensible defaults (localhost:5432, user postgres)
//
// A missing default file falls through to 2-4, but a file named explicitly via
// --config or TUSK_CONFIG that cannot be read is an error.
func Load() (*Config, error) {
	cfgPath, err := configPath()
	if err == nil {
		cfg, found, loadErr := loadFile(cfgPath)
		if found {
			if loadErr != nil {
				return nil, loadErr
			}
			if err := validateTopLevel(cfg); err != nil {
				return nil, fmt.Errorf("config %s: %w", cfgPath, err)
			}
			return cfg, nil
		}
		if explicitPath() != "" {
			return nil, fmt.Errorf("reading config %s: %w", cfgPath, loadErr)
		}
	}

	// Fall back to environment / defaults.
	profile := profileFromEnv()
	cfg := &Config{
		Profiles:       map[string]Profile{"default": profile},
		DefaultProfile: "default",
	}
	return cfg, nil
}

// loadFile reads and parses path. The trust check (see checkTrusted) is applied
// to the same open descriptor whose bytes are parsed, so the file cannot be
// swapped between the check and the read. found is false when the file cannot
// be opened (absent or unreadable), with err the open error: Load falls back to
// the environment unless the path was named explicitly. Any later error comes
// with found true.
func loadFile(path string) (cfg *Config, found bool, err error) {
	f, openErr := os.Open(path) //nolint:gosec // path from configPath(), not user input
	if openErr != nil {
		return nil, false, openErr
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, true, fmt.Errorf("reading config %s: %w", path, err)
	}
	cfg, err = decodeConfig(data)
	if err != nil {
		return nil, true, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if cfg.runsPrograms() {
		if err := checkTrusted(f, path); err != nil {
			return nil, true, err
		}
	}
	applyProfileDefaults(cfg)
	return cfg, true, nil
}

// runsPrograms reports whether any profile makes tusk execute an argv taken
// from the file: password_command or the exec tunnel method.
func (c *Config) runsPrograms() bool {
	for _, p := range c.Profiles {
		if len(p.PasswordCommand) > 0 {
			return true
		}
		if p.Connect != nil && (p.Connect.Via == "exec" || len(p.Connect.Command) > 0) {
			return true
		}
	}
	return false
}

// profileFromEnv builds a Profile from environment variables, falling back to
// sensible defaults when the variables are not set.
func profileFromEnv() Profile {
	p := Profile{
		Host:            envOrDefault("PGHOST", "localhost"),
		User:            envOrDefault("PGUSER", "postgres"),
		Password:        os.Getenv("PGPASSWORD"),
		Database:        envOrDefault("PGDATABASE", "postgres"),
		SSLMode:         envOrDefault("PGSSLMODE", "disable"),
		Port:            5432,
		RefreshInterval: DefaultRefreshInterval,
	}

	if url := os.Getenv("DATABASE_URL"); url != "" {
		p.URL = url
	}

	if portStr := os.Getenv("PGPORT"); portStr != "" {
		if v, err := strconv.Atoi(portStr); err == nil {
			p.Port = v
		}
	}

	return p
}

// ResolveProfile returns the named profile from the config. If name is empty,
// the default profile is used. If no profiles are configured, a profile is
// built from environment variables and defaults.
func (c *Config) ResolveProfile(name string) (Profile, error) {
	if name == "" {
		name = c.DefaultProfile
	}
	if name == "" {
		name = "default"
	}
	p, ok := c.Profiles[name]
	if !ok {
		return Profile{}, fmt.Errorf("profile %q not found", name)
	}
	if err := p.Validate(name); err != nil {
		return Profile{}, err
	}
	if err := validateProfile(name, p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// applyProfileDefaults fills in zero-value fields with sensible defaults for
// every profile in the config.
func applyProfileDefaults(cfg *Config) {
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	for name, p := range cfg.Profiles {
		// A service may supply the port, so don't shadow it with a default.
		if p.Port == 0 && p.Service == "" {
			p.Port = 5432
		}
		if p.RefreshInterval == 0 {
			p.RefreshInterval = DefaultRefreshInterval
		}
		cfg.Profiles[name] = p
	}
	if cfg.DefaultProfile == "" && len(cfg.Profiles) > 0 {
		// If there is exactly one profile, make it the default.
		if len(cfg.Profiles) == 1 {
			for k := range cfg.Profiles {
				cfg.DefaultProfile = k
			}
		}
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// SaveProfileRules writes ruleConfigs back to the given profile in
// the resolved config file (see SetPath), replacing only that profile's `rules:` sequence.
//
// It edits the file's YAML node tree in place rather than re-marshaling the
// whole Config, so comments, key ordering, and every other field (other
// profiles, connection URLs, env-derived values) are preserved untouched.
// Because only the rules subtree is rewritten, defaults injected by
// applyProfileDefaults (port, refresh_interval) and env-derived passwords are
// never persisted. The write is atomic (temp file + rename).
func SaveProfileRules(profileName string, ruleConfigs []rules.RuleConfig) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	root, err := loadConfigRoot(path)
	if err != nil {
		return err
	}

	profiles := ensureProfiles(root)
	profile := mapValue(profiles, profileName)
	if profile == nil || profile.Kind != yaml.MappingNode {
		profile = &yaml.Node{Kind: yaml.MappingNode}
		setMapValue(profiles, profileName, profile)
	}

	rulesNode, err := toNode(ruleConfigs)
	if err != nil {
		return fmt.Errorf("encoding rules: %w", err)
	}
	setMapValue(profile, "rules", rulesNode)
	ensureDefaultProfile(root, profileName)

	return writeConfigRoot(path, root)
}

// SaveProfile writes p to profiles.<name> in the resolved config file (see SetPath),
// preserving comments and every other profile (same node-edit approach as
// SaveProfileRules). An existing profile's rules: and notifiers: nodes are
// carried over when p has none, so saving connection details from the setup
// screen never drops rules added via the editor or configured notifiers. The write is atomic.
func SaveProfile(name string, p Profile) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	root, err := loadConfigRoot(path)
	if err != nil {
		return err
	}

	profiles := ensureProfiles(root)
	profNode, err := toNode(p)
	if err != nil {
		return fmt.Errorf("encoding profile: %w", err)
	}
	// Preserve existing rules and notifiers if we're only updating connection details.
	if existing := mapValue(profiles, name); existing != nil && existing.Kind == yaml.MappingNode {
		if r := mapValue(existing, "rules"); r != nil && len(p.Rules) == 0 {
			setMapValue(profNode, "rules", r)
		}
		if n := mapValue(existing, "notifiers"); n != nil && len(p.Notifiers) == 0 {
			setMapValue(profNode, "notifiers", n)
		}
	}
	// The setup screen only knows connection details; never drop the rest.
	if existing := mapValue(profiles, name); existing != nil && existing.Kind == yaml.MappingNode {
		for _, key := range []string{"protect", "max_actions_per_tick", "max_actions_per_minute", "readonly", "confirm_kills", "color", "refresh_interval", "skin", "aliases", "hotkeys", "plugins"} {
			if mapValue(profNode, key) == nil {
				if n := mapValue(existing, key); n != nil {
					setMapValue(profNode, key, n)
				}
			}
		}
	}
	setMapValue(profiles, name, profNode)
	ensureDefaultProfile(root, name)

	return writeConfigRoot(path, root)
}

// loadConfigRoot reads the config file into its root mapping node (preserving
// comments), or returns a fresh mapping node if the file does not exist.
func loadConfigRoot(path string) (*yaml.Node, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}
	data, err := os.ReadFile(path) //nolint:gosec // path from configPath(), not user input
	if err != nil {
		if os.IsNotExist(err) {
			return root, nil
		}
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		root = doc.Content[0]
	}
	return root, nil
}

// writeConfigRoot atomically writes root to path with 2-space indent (matching
// the documented config style and minimizing diffs).
func writeConfigRoot(path string, root *yaml.Node) error {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}
	_ = enc.Close()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return os.Rename(tmp, path)
}

// ensureProfiles returns the profiles mapping node, creating it if absent.
func ensureProfiles(root *yaml.Node) *yaml.Node {
	profiles := mapValue(root, "profiles")
	if profiles == nil || profiles.Kind != yaml.MappingNode {
		profiles = &yaml.Node{Kind: yaml.MappingNode}
		setMapValue(root, "profiles", profiles)
	}
	return profiles
}

// ensureDefaultProfile sets default_profile to name when it is not already set,
// so a freshly created file round-trips.
func ensureDefaultProfile(root *yaml.Node, name string) {
	if mapValue(root, "default_profile") == nil {
		setMapValue(root, "default_profile", &yaml.Node{
			Kind: yaml.ScalarNode, Tag: "!!str", Value: name,
		})
	}
}

// mapValue returns the value node for key in a mapping node, or nil if absent.
// Mapping content alternates key, value, key, value, ...
func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// setMapValue replaces the value for key in a mapping node, or appends the
// key/value pair if the key is absent.
func setMapValue(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		val,
	)
}

// toNode marshals v and returns its top-level node (unwrapping the document).
func toNode(v any) (*yaml.Node, error) {
	data, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.SequenceNode}, nil
	}
	return doc.Content[0], nil
}
