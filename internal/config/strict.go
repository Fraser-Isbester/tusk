package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// decodeConfig parses config YAML strictly: a key tusk does not know is an
// error, not something to ignore. A typo such as `read_only: true` would
// otherwise silently leave a profile that is meant to be read-only able to
// cancel and terminate sessions.
//
// The first pass walks the YAML tree against the config types to name the
// offending key, its line and the profile, and to suggest the nearest known
// key. Decoding with KnownFields(true) afterwards is the backstop for anything
// that pass does not model.
func decodeConfig(data []byte) (*Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) > 0 {
		if err := checkKnownKeys(doc.Content[0], reflect.TypeFor[Config](), ""); err != nil {
			return nil, err
		}
	}
	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return cfg, nil
}

// checkKnownKeys reports the first mapping key under n that is not a yaml field
// of t. path names where n sits, for the message.
func checkKnownKeys(n *yaml.Node, t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return nil // a type error, reported by the decoder
		}
		fields := yamlFields(t)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, val := n.Content[i], n.Content[i+1]
			ft, ok := fields[key.Value]
			if !ok {
				return unknownKeyError(key, fields, path)
			}
			if err := checkKnownKeys(val, ft, joinPath(path, key.Value)); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return nil
		}
		for i, item := range n.Content {
			if err := checkKnownKeys(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		if n.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := checkKnownKeys(n.Content[i+1], t.Elem(), joinPath(path, n.Content[i].Value)); err != nil {
				return err
			}
		}
	}
	return nil
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// yamlFields maps the yaml key of each field of struct type t to its type. The
// fields of a struct marked `yaml:",inline"` count as fields of t, as they do
// for the decoder.
func yamlFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	addYAMLFields(t, fields)
	return fields
}

func addYAMLFields(t reflect.Type, fields map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if slices.Contains(strings.Split(opts, ","), "inline") {
			if ft := f.Type; ft.Kind() == reflect.Struct {
				addYAMLFields(ft, fields)
				continue
			}
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		fields[name] = f.Type
	}
}

func unknownKeyError(key *yaml.Node, fields map[string]reflect.Type, path string) error {
	where := "the config file"
	if path != "" {
		where = path
	}
	msg := fmt.Sprintf("line %d: unknown key %q in %s", key.Line, key.Value, where)
	if best := nearestKey(key.Value, fields); best != "" {
		msg += fmt.Sprintf(" (did you mean %q?)", best)
	}
	return errors.New(msg)
}

// nearestKey returns the known key closest to got: the same letters ignoring
// case, "_" and "-", or within two edits. Empty when nothing is close.
func nearestKey(got string, fields map[string]reflect.Type) string {
	norm := func(s string) string {
		return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(s))
	}
	best, bestDist := "", 3
	for k := range fields {
		if norm(k) == norm(got) {
			return k
		}
		if d := editDistance(norm(got), norm(k)); d < bestDist || (d == bestDist && k < best) {
			best, bestDist = k, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
