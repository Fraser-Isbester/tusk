package notify

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/fraser-isbester/tusk/internal/rules"
)

// Notifier types.
const (
	TypeWebhook = "webhook"
	TypeSlack   = "slack"
)

const (
	defaultTimeout = 5 * time.Second
	maxTimeout     = time.Minute
	// DefaultDedupe bounds repeats of the same (rule, pid, event) per notifier.
	DefaultDedupe = 60 * time.Second
)

// Config is the YAML definition of a profile-level notifier.
type Config struct {
	Type          string            `yaml:"type"`
	URL           string            `yaml:"url,omitempty"`
	URLEnv        string            `yaml:"url_env,omitempty"`
	On            []string          `yaml:"on,omitempty"`
	Headers       map[string]string `yaml:"headers,omitempty"`
	Timeout       time.Duration     `yaml:"timeout,omitempty"`
	MinInterval   time.Duration     `yaml:"min_interval,omitempty"`
	Dedupe        *time.Duration    `yaml:"dedupe,omitempty"` // nil: DefaultDedupe; 0: disabled
	AllowInsecure bool              `yaml:"allow_insecure,omitempty"`
}

// Env supplies what validation and construction need from the outside world.
type Env struct {
	LookupEnv func(string) (string, bool)
	// Client is used as a template: redirects are always disabled on the copy
	// each notifier makes. nil selects a default client.
	Client  *http.Client
	Version string // reported in webhook payloads
	// Clock is used to interpret Retry-After dates; default RealClock.
	Clock Clock
}

// Spec is one validated, constructed notifier with its delivery policy.
type Spec struct {
	Name        string
	Notifier    Notifier
	On          map[string]bool
	MinInterval time.Duration
	Dedupe      time.Duration
}

// Plan is the complete notification setup for one profile: what the dispatcher
// is swapped to on start and on every reload.
type Plan struct {
	Profile string
	Specs   []Spec
	// Routes maps a rule name to the notifiers it references.
	Routes map[string][]string
}

var (
	headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	envRef     = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// NewPlan validates the notifiers of a profile and the rules that reference
// them, resolves secrets from the environment, and constructs the notifiers.
// Errors name the profile and the notifier or rule at fault and never contain
// URLs, header values or environment values.
func NewPlan(profile string, cfgs map[string]Config, ruleCfgs []rules.RuleConfig, env Env) (Plan, error) {
	if env.LookupEnv == nil {
		return Plan{}, errors.New("notify: Env.LookupEnv is required")
	}
	plan := Plan{Profile: profile, Routes: map[string][]string{}}

	names := make([]string, 0, len(cfgs))
	for n := range cfgs {
		names = append(names, n)
	}
	sort.Strings(names)

	var errs []error
	for _, name := range names {
		spec, err := buildSpec(profile, name, cfgs[name], env)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %q: notifier %q: %w", profile, name, err))
			continue
		}
		plan.Specs = append(plan.Specs, spec)
	}

	for _, r := range ruleCfgs {
		seen := map[string]bool{}
		for _, n := range r.Notify {
			if _, ok := cfgs[n]; !ok {
				errs = append(errs, fmt.Errorf("profile %q: rule %q: notify references undefined notifier %q", profile, r.Name, n))
				continue
			}
			if !seen[n] {
				seen[n] = true
				plan.Routes[r.Name] = append(plan.Routes[r.Name], n)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func buildSpec(profile, name string, c Config, env Env) (Spec, error) {
	if name == "" {
		return Spec{}, errors.New("name must not be empty")
	}
	if c.Type != TypeWebhook && c.Type != TypeSlack {
		return Spec{}, fmt.Errorf("unknown type %q (want %q or %q)", c.Type, TypeWebhook, TypeSlack)
	}

	on := map[string]bool{}
	events := c.On
	if len(events) == 0 {
		events = DefaultOn
	}
	for _, e := range events {
		if !validEvents[e] {
			return Spec{}, fmt.Errorf("unknown event %q in on (want detected, sent, error, closed or dry_run)", e)
		}
		on[e] = true
	}

	if (c.URL == "") == (c.URLEnv == "") {
		return Spec{}, errors.New("exactly one of url and url_env must be set")
	}
	raw := c.URL
	if c.URLEnv != "" {
		v, ok := env.LookupEnv(c.URLEnv)
		if !ok || v == "" {
			return Spec{}, fmt.Errorf("url_env %s is not set", c.URLEnv)
		}
		raw = v
	}
	// url.Parse errors quote the input, and the URL is a secret: say nothing about it.
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return Spec{}, errors.New("url is not a valid absolute URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !c.AllowInsecure && !isLoopback(u.Hostname()) {
			return Spec{}, errors.New("url must use https (http is only allowed for localhost or with allow_insecure: true)")
		}
	default:
		return Spec{}, errors.New("url scheme must be http or https")
	}

	timeout := c.Timeout
	switch {
	case timeout == 0:
		timeout = defaultTimeout
	case timeout < 0 || timeout > maxTimeout:
		return Spec{}, fmt.Errorf("timeout must be between 0 and %s", maxTimeout)
	}
	if c.MinInterval < 0 {
		return Spec{}, errors.New("min_interval must not be negative")
	}
	dedupe := DefaultDedupe
	if c.Dedupe != nil {
		if *c.Dedupe < 0 {
			return Spec{}, errors.New("dedupe must not be negative")
		}
		dedupe = *c.Dedupe
	}

	headers, err := expandHeaders(c.Headers, env.LookupEnv)
	if err != nil {
		return Spec{}, err
	}

	clock := env.Clock
	if clock == nil {
		clock = RealClock{}
	}
	t := transport{url: raw, headers: headers, client: newClient(env.Client, timeout), now: clock.Now}
	var n Notifier
	switch c.Type {
	case TypeWebhook:
		n = &Webhook{transport: t, profile: profile, version: env.Version}
	case TypeSlack:
		n = &Slack{transport: t, profile: profile}
	}
	return Spec{Name: name, Notifier: n, On: on, MinInterval: c.MinInterval, Dedupe: dedupe}, nil
}

func expandHeaders(in map[string]string, lookup func(string) (string, bool)) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !headerName.MatchString(k) {
			return nil, fmt.Errorf("header name %q is invalid", k)
		}
		var missing string
		v := envRef.ReplaceAllStringFunc(in[k], func(ref string) string {
			name := envRef.FindStringSubmatch(ref)[1]
			val, ok := lookup(name)
			if !ok {
				if missing == "" {
					missing = name
				}
				return ""
			}
			return val
		})
		if missing != "" {
			return nil, fmt.Errorf("header %q references unset environment variable %s", k, missing)
		}
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("header %q value must not contain line breaks", k)
		}
		out[k] = v
	}
	return out, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
