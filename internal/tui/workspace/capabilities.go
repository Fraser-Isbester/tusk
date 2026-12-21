package workspace

import "strings"

// KeyHint represents a single keyboard shortcut hint rendered in the TUI footer.
type KeyHint struct {
	Key   string
	Label string
}

// KeyHints returns the contextual key hints for view under caps.
// Write actions (cancel, terminate, edit rules, plugins) are omitted whenever
// the corresponding capability is false (including when ReadOnly is true).
func KeyHints(view string, caps Capabilities) []KeyHint {
	hints := make([]KeyHint, 0, 10)

	switch view {
	case "queries", "transactions":
		hints = append(hints,
			KeyHint{Key: "Enter", Label: "detail"},
			KeyHint{Key: "y", Label: "copy"},
		)
		if caps.CanExplain {
			hints = append(hints, KeyHint{Key: "e", Label: "explain"})
		}
		if caps.CanCancel {
			hints = append(hints, KeyHint{Key: "c", Label: "cancel"})
		}
		if caps.CanTerminate {
			hints = append(hints, KeyHint{Key: "t", Label: "terminate"})
		}
		hints = append(hints,
			KeyHint{Key: "/", Label: "filter"},
			KeyHint{Key: "p", Label: "pause"},
		)

	case "locks", "sessions":
		hints = append(hints,
			KeyHint{Key: "Enter", Label: "detail"},
			KeyHint{Key: "y", Label: "copy"},
		)
		if caps.CanTerminate {
			hints = append(hints, KeyHint{Key: "t", Label: "terminate"})
		}
		hints = append(hints,
			KeyHint{Key: "/", Label: "filter"},
			KeyHint{Key: "p", Label: "pause"},
		)

	case "slow":
		hints = append(hints,
			KeyHint{Key: "Enter", Label: "detail"},
			KeyHint{Key: "y", Label: "copy"},
		)
		if caps.CanExplain {
			hints = append(hints, KeyHint{Key: "e", Label: "explain"})
		}
		hints = append(hints, KeyHint{Key: "/", Label: "filter"})

	case "rules":
		hints = append(hints, KeyHint{Key: "Enter", Label: "detail"})
		if caps.CanEditRules {
			hints = append(hints,
				KeyHint{Key: "a", Label: "add"},
				KeyHint{Key: "e", Label: "edit"},
				KeyHint{Key: "d", Label: "delete"},
			)
		}

	default:
		hints = append(hints,
			KeyHint{Key: "Enter", Label: "detail"},
			KeyHint{Key: "y", Label: "copy"},
			KeyHint{Key: "/", Label: "filter"},
		)
	}

	if caps.CanRunPlugins {
		hints = append(hints, KeyHint{Key: "P", Label: "plugins"})
	}
	hints = append(hints, KeyHint{Key: ":", Label: "cmd"})

	return hints
}

// FormatKeyHints renders hints as a compact, space-separated footer string.
func FormatKeyHints(hints []KeyHint) string {
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = h.Key + ":" + h.Label
	}
	return strings.Join(parts, "  ")
}
