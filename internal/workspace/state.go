package workspace

import "slices"

// DrawerState describes the layout state of the side drawer.
type DrawerState uint8

const (
	// DrawerClosed hides the drawer.
	DrawerClosed DrawerState = iota
	// DrawerSide docks the drawer alongside the active view.
	DrawerSide
	// DrawerTakeover expands the drawer across the workspace.
	DrawerTakeover
)

// String returns the canonical string name of a DrawerState.
func (d DrawerState) String() string {
	switch d {
	case DrawerClosed:
		return "closed"
	case DrawerSide:
		return "side"
	case DrawerTakeover:
		return "takeover"
	default:
		return "unknown"
	}
}

// Valid reports whether d is a defined DrawerState.
func (d DrawerState) Valid() bool {
	return d <= DrawerTakeover
}

// Capabilities describes which interactive actions are permitted in the current
// workspace session. All write capabilities are strictly false when ReadOnly is
// true.
type Capabilities struct {
	CanCancel     bool
	CanTerminate  bool
	CanExplain    bool
	CanEditRules  bool
	CanRunPlugins bool
}

// DefaultCapabilities returns the standard capability set for a writable session.
func DefaultCapabilities() Capabilities {
	return Capabilities{
		CanCancel:     true,
		CanTerminate:  true,
		CanExplain:    true,
		CanEditRules:  true,
		CanRunPlugins: true,
	}
}

// Effective returns the capabilities gated by readOnly. When readOnly is true,
// every write capability is strictly disabled.
func (c Capabilities) Effective(readOnly bool) Capabilities {
	if !readOnly {
		return c
	}
	return Capabilities{
		CanCancel:     false,
		CanTerminate:  false,
		CanExplain:    c.CanExplain,
		CanEditRules:  false,
		CanRunPlugins: false,
	}
}

// State is the pure, UI-agnostic state of a Tusk TUI workspace.
type State struct {
	Revision     uint64
	ActiveView   string
	ViewStack    []string
	DetailPage   string
	Modal        string
	Drawer       DrawerState
	ReadOnly     bool
	Capabilities Capabilities

	baseCaps Capabilities
}

// NewState constructs an initial workspace State, enforcing ReadOnly gating on
// Capabilities.
func NewState(initialView string, readOnly bool, caps Capabilities) State {
	return State{
		ActiveView:   initialView,
		ReadOnly:     readOnly,
		Capabilities: caps.Effective(readOnly),
		baseCaps:     caps,
	}
}

// Clone returns a deep copy of State so callers cannot alias ViewStack.
func (s State) Clone() State {
	s.ViewStack = slices.Clone(s.ViewStack)
	return s
}
