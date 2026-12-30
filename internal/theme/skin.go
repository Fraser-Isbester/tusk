package theme

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v2"
	"gopkg.in/yaml.v3"
)

// Skin defines a color palette for the TUI, loadable from a built-in name or a
// YAML file. Unspecified color fields inherit from the default skin when
// applied.
type Skin struct {
	Name         string `yaml:"name,omitempty"`
	Logo         string `yaml:"logo,omitempty"`
	Label        string `yaml:"label,omitempty"`
	Value        string `yaml:"value,omitempty"`
	HeaderBg     string `yaml:"header_bg,omitempty"`
	TableHeader  string `yaml:"table_header,omitempty"`
	Fg           string `yaml:"fg,omitempty"`
	Border       string `yaml:"border,omitempty"`
	BorderActive string `yaml:"border_active,omitempty"`
	Accent       string `yaml:"accent,omitempty"`
	Ok           string `yaml:"ok,omitempty"`
	Warning      string `yaml:"warning,omitempty"`
	Error        string `yaml:"error,omitempty"`
	Muted        string `yaml:"muted,omitempty"`
	SelectedBg   string `yaml:"selected_bg,omitempty"`
	SelectedFg   string `yaml:"selected_fg,omitempty"`
	BadgeBg      string `yaml:"badge_bg,omitempty"`
	BadgeFg      string `yaml:"badge_fg,omitempty"`
}

var (
	ColorAccent  = tcell.NewRGBColor(0x00, 0xD7, 0xFF)
	ColorBadgeBg = tcell.NewRGBColor(0x00, 0x5F, 0xAF)
	ColorBadgeFg = tcell.ColorWhite

	skinMu     sync.RWMutex
	activeSkin = builtinSkins["default"]
)

var builtinSkins = map[string]Skin{
	"default": {
		Name:         "default",
		Logo:         "#00d7ff",
		Label:        "#d78700",
		Value:        "#ffffff",
		HeaderBg:     "#303030",
		TableHeader:  "#d78700",
		Fg:           "#d0d0d0",
		Border:       "#005faf",
		BorderActive: "#0087af",
		Accent:       "#00d7ff",
		Ok:           "#00d700",
		Warning:      "#ffd700",
		Error:        "#ff5f5f",
		Muted:        "#585858",
		SelectedBg:   "#005faf",
		SelectedFg:   "#ffffff",
		BadgeBg:      "#005faf",
		BadgeFg:      "#ffffff",
	},
	"dracula": {
		Name:         "dracula",
		Logo:         "#bd93f9",
		Label:        "#ffb86c",
		Value:        "#f8f8f2",
		HeaderBg:     "#44475a",
		TableHeader:  "#8be9fd",
		Fg:           "#f8f8f2",
		Border:       "#6272a4",
		BorderActive: "#bd93f9",
		Accent:       "#ff79c6",
		Ok:           "#50fa7b",
		Warning:      "#f1fa8c",
		Error:        "#ff5555",
		Muted:        "#6272a4",
		SelectedBg:   "#44475a",
		SelectedFg:   "#f8f8f2",
		BadgeBg:      "#bd93f9",
		BadgeFg:      "#282a36",
	},
	"nord": {
		Name:         "nord",
		Logo:         "#88c0d0",
		Label:        "#81a1c1",
		Value:        "#eceff4",
		HeaderBg:     "#3b4252",
		TableHeader:  "#88c0d0",
		Fg:           "#d8dee9",
		Border:       "#4c566a",
		BorderActive: "#88c0d0",
		Accent:       "#8fbcbb",
		Ok:           "#a3be8c",
		Warning:      "#ebcb8b",
		Error:        "#bf616a",
		Muted:        "#4c566a",
		SelectedBg:   "#434c5e",
		SelectedFg:   "#eceff4",
		BadgeBg:      "#5e81ac",
		BadgeFg:      "#eceff4",
	},
	"solarized-dark": {
		Name:         "solarized-dark",
		Logo:         "#2aa198",
		Label:        "#b58900",
		Value:        "#fdf6e3",
		HeaderBg:     "#073642",
		TableHeader:  "#268bd2",
		Fg:           "#839496",
		Border:       "#586e75",
		BorderActive: "#2aa198",
		Accent:       "#268bd2",
		Ok:           "#859900",
		Warning:      "#b58900",
		Error:        "#dc322f",
		Muted:        "#586e75",
		SelectedBg:   "#073642",
		SelectedFg:   "#eee8d5",
		BadgeBg:      "#268bd2",
		BadgeFg:      "#fdf6e3",
	},
	"monokai": {
		Name:         "monokai",
		Logo:         "#66d9ef",
		Label:        "#fd971f",
		Value:        "#f8f8f2",
		HeaderBg:     "#3e3d32",
		TableHeader:  "#a6e22e",
		Fg:           "#f8f8f2",
		Border:       "#75715e",
		BorderActive: "#f92672",
		Accent:       "#ae81ff",
		Ok:           "#a6e22e",
		Warning:      "#e6db74",
		Error:        "#f92672",
		Muted:        "#75715e",
		SelectedBg:   "#49483e",
		SelectedFg:   "#f8f8f2",
		BadgeBg:      "#f92672",
		BadgeFg:      "#f8f8f2",
	},
	"high-contrast": {
		Name:         "high-contrast",
		Logo:         "#00ffff",
		Label:        "#ffff00",
		Value:        "#ffffff",
		HeaderBg:     "#1c1c1c",
		TableHeader:  "#ffff00",
		Fg:           "#ffffff",
		Border:       "#ffffff",
		BorderActive: "#00ffff",
		Accent:       "#00ffff",
		Ok:           "#00ff00",
		Warning:      "#ffff00",
		Error:        "#ff0000",
		Muted:        "#a0a0a0",
		SelectedBg:   "#ffffff",
		SelectedFg:   "#000000",
		BadgeBg:      "#ffff00",
		BadgeFg:      "#000000",
	},
}

// BuiltinSkinNames returns the sorted names of all built-in skins.
func BuiltinSkinNames() []string {
	names := make([]string, 0, len(builtinSkins))
	for k := range builtinSkins {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// CurrentSkin returns the currently applied skin.
func CurrentSkin() Skin {
	skinMu.RLock()
	defer skinMu.RUnlock()
	return activeSkin
}

// LoadSkin resolves a skin by built-in name, by searching searchDirs for
// <name>.yaml or <name>.yml, or by reading nameOrPath directly as a YAML file.
// An empty nameOrPath returns the default skin.
func LoadSkin(nameOrPath string, searchDirs ...string) (Skin, error) {
	key := strings.TrimSpace(nameOrPath)
	if key == "" {
		return builtinSkins["default"], nil
	}
	if s, ok := builtinSkins[strings.ToLower(key)]; ok {
		return s, nil
	}

	// Search <dir>/<name>.yaml and <dir>/<name>.yml when key is a plain name.
	if !strings.ContainsAny(key, `/\`) {
		for _, dir := range searchDirs {
			if strings.TrimSpace(dir) == "" {
				continue
			}
			for _, ext := range []string{".yaml", ".yml"} {
				candidate := filepath.Join(dir, key+ext)
				if _, err := os.Stat(candidate); err == nil {
					return loadSkinFile(candidate, key)
				}
			}
		}
	}

	// Fall back to direct file path.
	if _, err := os.Stat(key); err == nil {
		base := strings.TrimSuffix(filepath.Base(key), filepath.Ext(key))
		return loadSkinFile(key, base)
	}

	return Skin{}, fmt.Errorf("skin %q not found (built-ins: %s)", key, strings.Join(BuiltinSkinNames(), ", "))
}

func loadSkinFile(path, fallbackName string) (Skin, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: skin file path is explicitly configured by the user.
	if err != nil {
		return Skin{}, fmt.Errorf("read skin %q: %w", path, err)
	}
	var s Skin
	if err := yaml.Unmarshal(data, &s); err != nil {
		return Skin{}, fmt.Errorf("parse skin %q: %w", path, err)
	}
	if s.Name == "" {
		s.Name = fallbackName
	}
	if err := ValidateSkin(s); err != nil {
		return Skin{}, fmt.Errorf("invalid skin %q: %w", path, err)
	}
	return s, nil
}

// ValidateSkin checks that every non-empty color field in s is a valid tcell
// color name or #RRGGBB hex value.
func ValidateSkin(s Skin) error {
	fields := []struct {
		name string
		val  string
	}{
		{"logo", s.Logo},
		{"label", s.Label},
		{"value", s.Value},
		{"header_bg", s.HeaderBg},
		{"table_header", s.TableHeader},
		{"fg", s.Fg},
		{"border", s.Border},
		{"border_active", s.BorderActive},
		{"accent", s.Accent},
		{"ok", s.Ok},
		{"warning", s.Warning},
		{"error", s.Error},
		{"muted", s.Muted},
		{"selected_bg", s.SelectedBg},
		{"selected_fg", s.SelectedFg},
		{"badge_bg", s.BadgeBg},
		{"badge_fg", s.BadgeFg},
	}
	for _, f := range fields {
		if strings.TrimSpace(f.val) == "" {
			continue
		}
		if _, err := ParseColor(f.val); err != nil {
			return fmt.Errorf("field %s: %w", f.name, err)
		}
	}
	return nil
}

// ApplySkin updates the package-level theme colors from s. Any empty or invalid
// field falls back to the default skin so the UI never receives an unusable
// palette.
func ApplySkin(s Skin) {
	def := builtinSkins["default"]
	resolve := func(val, fallback string) tcell.Color {
		if strings.TrimSpace(val) != "" {
			if c, err := ParseColor(val); err == nil && c != tcell.ColorDefault {
				return c
			}
		}
		c, _ := ParseColor(fallback)
		return c
	}

	skinMu.Lock()
	defer skinMu.Unlock()

	ColorLogo = resolve(s.Logo, def.Logo)
	ColorLabel = resolve(s.Label, def.Label)
	ColorValue = resolve(s.Value, def.Value)
	ColorHeaderBg = resolve(s.HeaderBg, def.HeaderBg)
	ColorTableHeader = resolve(s.TableHeader, def.TableHeader)
	ColorFg = resolve(s.Fg, def.Fg)
	ColorBorder = resolve(s.Border, def.Border)
	ColorBorderActive = resolve(s.BorderActive, def.BorderActive)
	ColorAccent = resolve(s.Accent, def.Accent)
	ColorGreen = resolve(s.Ok, def.Ok)
	ColorYellow = resolve(s.Warning, def.Warning)
	ColorRed = resolve(s.Error, def.Error)
	ColorDim = resolve(s.Muted, def.Muted)
	ColorSelectedBg = resolve(s.SelectedBg, def.SelectedBg)
	ColorSelectedFg = resolve(s.SelectedFg, def.SelectedFg)
	ColorBadgeBg = resolve(s.BadgeBg, def.BadgeBg)
	ColorBadgeFg = resolve(s.BadgeFg, def.BadgeFg)

	SelectedStyle = tcell.StyleDefault.
		Foreground(ColorSelectedFg).
		Background(ColorSelectedBg).
		Attributes(tcell.AttrBold)

	activeSkin = s
}
