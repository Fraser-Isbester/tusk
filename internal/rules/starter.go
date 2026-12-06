package rules

import (
	_ "embed"
	"fmt"

	"gopkg.in/yaml.v3"
)

//go:embed starter.yaml
var starterYAML []byte

// StarterYAML returns the commented starter rule pack as YAML. The document is
// a top-level `rules:` mapping so it can be printed as-is or pasted under a
// profile.
func StarterYAML() []byte {
	return append([]byte(nil), starterYAML...)
}

// StarterRules returns the starter rule pack decoded into RuleConfigs.
func StarterRules() ([]RuleConfig, error) {
	var doc struct {
		Rules []RuleConfig `yaml:"rules"`
	}
	if err := yaml.Unmarshal(starterYAML, &doc); err != nil {
		return nil, fmt.Errorf("decoding starter rules: %w", err)
	}
	return doc.Rules, nil
}
