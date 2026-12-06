package config

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

// ErrProfileHasRules is returned by AddProfileRulesYAML when the target profile
// already defines rules; existing rules are never overwritten or reordered.
var ErrProfileHasRules = errors.New("profile already has rules")

// AddProfileRulesYAML installs a rule pack into profiles.<profileName>.rules in
// ~/.config/tusk/config.yaml, but only if that profile has no rules yet
// (missing, null, or empty). rulesYAML is a YAML document with a top-level
// `rules:` sequence; its comments are carried into the config.
//
// Like SaveProfileRules it edits the YAML node tree in place, so the rest of
// the file (comments, ordering, other profiles) is untouched, and the write is
// atomic. It returns ErrProfileHasRules, leaving the file unmodified, when the
// profile already has rules.
func AddProfileRulesYAML(profileName string, rulesYAML []byte) error {
	var pack yaml.Node
	if err := yaml.Unmarshal(rulesYAML, &pack); err != nil {
		return fmt.Errorf("parsing rule pack: %w", err)
	}
	var packRules *yaml.Node
	if len(pack.Content) > 0 {
		packRules = mapValue(pack.Content[0], "rules")
	}
	if packRules == nil || packRules.Kind != yaml.SequenceNode {
		return errors.New("rule pack has no top-level rules: sequence")
	}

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
	if existing := mapValue(profile, "rules"); existing != nil && existing.Kind == yaml.SequenceNode && len(existing.Content) > 0 {
		return fmt.Errorf("%w: %q has %d", ErrProfileHasRules, profileName, len(existing.Content))
	}

	setMapValue(profile, "rules", packRules)
	ensureDefaultProfile(root, profileName)

	return writeConfigRoot(path, root)
}
