package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const redactedPlaceholder = "[REDACTED]"

// DefaultKeyCommandTimeout bounds how long apiKeyCommand may run.
const DefaultKeyCommandTimeout = 5 * time.Second

// SecretString wraps an API key so it cannot accidentally leak into logs,
// fmt formatting, JSON, or transcripts.
type SecretString struct {
	val string
}

// NewSecret wraps raw in a SecretString.
func NewSecret(raw string) SecretString {
	return SecretString{val: raw}
}

// Value returns the underlying secret. Callers must only pass this to an
// outbound HTTP Authorization header and never log, display, or persist it.
func (s SecretString) Value() string { return s.val }

// IsEmpty reports whether the secret has no value.
func (s SecretString) IsEmpty() bool { return s.val == "" }

// String always returns a redacted placeholder.
func (s SecretString) String() string {
	if s.val == "" {
		return ""
	}
	return redactedPlaceholder
}

// GoString always returns a redacted placeholder.
func (s SecretString) GoString() string { return "SecretString(" + redactedPlaceholder + ")" }

// MarshalText implements encoding.TextMarshaler without exposing the secret.
func (s SecretString) MarshalText() ([]byte, error) {
	if s.val == "" {
		return nil, nil
	}
	return []byte(redactedPlaceholder), nil
}

// MarshalJSON implements json.Marshaler without exposing the secret.
func (s SecretString) MarshalJSON() ([]byte, error) {
	if s.val == "" {
		return []byte(`""`), nil
	}
	return []byte(`"` + redactedPlaceholder + `"`), nil
}

// KeyConfig specifies how to resolve an agent API key. Keys are never stored
// inline in config; they come strictly from an environment variable or a
// command.
type KeyConfig struct {
	APIKeyEnv     string
	APIKeyCommand []string
	// Timeout bounds APIKeyCommand; zero uses DefaultKeyCommandTimeout.
	Timeout time.Duration
	// LookupEnv overrides os.LookupEnv in tests.
	LookupEnv func(string) (string, bool)
}

// ResolveAPIKey resolves the API key from cfg.APIKeyEnv or cfg.APIKeyCommand.
// If neither is configured, it returns an empty SecretString and nil error so
// callers can fall back to offline/demo mode.
func ResolveAPIKey(ctx context.Context, cfg KeyConfig) (SecretString, error) {
	envName := strings.TrimSpace(cfg.APIKeyEnv)
	if envName != "" && len(cfg.APIKeyCommand) > 0 {
		return SecretString{}, errors.New("configure either apiKeyEnv or apiKeyCommand, not both")
	}

	if envName != "" {
		lookup := cfg.LookupEnv
		if lookup == nil {
			lookup = os.LookupEnv
		}
		v, ok := lookup(envName)
		if !ok || strings.TrimSpace(v) == "" {
			return SecretString{}, fmt.Errorf("environment variable %q is not set or empty", envName)
		}
		return NewSecret(strings.TrimSpace(v)), nil
	}

	if len(cfg.APIKeyCommand) > 0 {
		return runKeyCommand(ctx, cfg.APIKeyCommand, cfg.Timeout)
	}

	return SecretString{}, nil
}

func runKeyCommand(ctx context.Context, argv []string, timeout time.Duration) (SecretString, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return SecretString{}, errors.New("apiKeyCommand is empty")
	}
	if timeout <= 0 {
		timeout = DefaultKeyCommandTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // G204: apiKeyCommand is explicitly configured by the user.
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	// Never pass agent API keys to child processes.
	cmd.Env = ScrubEnv(os.Environ())

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		// Do not include stdout/stderr in the error in case the command
		// printed partial key material before failing.
		return SecretString{}, fmt.Errorf("apiKeyCommand %q failed: %w", argv[0], err)
	}

	key := strings.TrimSpace(stdout.String())
	if key == "" {
		return SecretString{}, fmt.Errorf("apiKeyCommand %q produced empty output", argv[0])
	}
	return NewSecret(key), nil
}

// defaultSensitiveEnvVars are stripped from child process environments so
// agent credentials never leak into subprocesses.
var defaultSensitiveEnvVars = []string{
	"ANTHROPIC_API_KEY",
	"OPENAI_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_API_KEY",
	"TUSK_API_KEY",
}

// ScrubEnv returns a copy of env with known agent API key variables (and any
// extraNames) removed.
func ScrubEnv(env []string, extraNames ...string) []string {
	deny := make(map[string]struct{}, len(defaultSensitiveEnvVars)+len(extraNames))
	for _, k := range defaultSensitiveEnvVars {
		deny[strings.ToUpper(k)] = struct{}{}
	}
	for _, k := range extraNames {
		if k = strings.TrimSpace(k); k != "" {
			deny[strings.ToUpper(k)] = struct{}{}
		}
	}

	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, blocked := deny[strings.ToUpper(name)]; blocked {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Redactor strips registered secrets from arbitrary text and errors so keys
// never appear in transcripts, logs, or UI error banners.
type Redactor struct {
	mu      sync.RWMutex
	secrets []string
}

// NewRedactor creates a Redactor pre-loaded with the given secrets.
func NewRedactor(secrets ...SecretString) *Redactor {
	r := &Redactor{}
	for _, s := range secrets {
		r.Add(s)
	}
	return r
}

// Add registers a secret to be scrubbed by Redact.
func (r *Redactor) Add(s SecretString) {
	if r == nil || s.IsEmpty() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.secrets {
		if existing == s.val {
			return
		}
	}
	r.secrets = append(r.secrets, s.val)
}

// Redact replaces every registered secret in text with [REDACTED].
func (r *Redactor) Redact(text string) string {
	if r == nil || text == "" {
		return text
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := text
	for _, sec := range r.secrets {
		if sec != "" {
			out = strings.ReplaceAll(out, sec, redactedPlaceholder)
		}
	}
	return out
}

// RedactError returns an error whose message has all registered secrets
// scrubbed. Returns nil if err is nil.
func (r *Redactor) RedactError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.Redact(err.Error()))
}
