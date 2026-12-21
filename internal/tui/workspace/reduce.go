package workspace

// Event is a closed sum type of workspace inputs handled by Reduce.
type Event interface {
	workspaceEvent()
}

// SwitchViewEvent switches the active top-level view, pushing the previous view
// onto ViewStack and clearing any open detail page or modal.
type SwitchViewEvent struct {
	View string
}

func (SwitchViewEvent) workspaceEvent() {}

// OpenDetailEvent opens a detail page over the active view.
type OpenDetailEvent struct {
	Page string
}

func (OpenDetailEvent) workspaceEvent() {}

// CloseDetailEvent closes the active detail page, if any.
type CloseDetailEvent struct{}

func (CloseDetailEvent) workspaceEvent() {}

// OpenModalEvent opens a modal dialog over the workspace.
type OpenModalEvent struct {
	Modal string
}

func (OpenModalEvent) workspaceEvent() {}

// CloseModalEvent closes the active modal dialog, if any.
type CloseModalEvent struct{}

func (CloseModalEvent) workspaceEvent() {}

// ToggleDrawerEvent cycles the drawer state:
// DrawerClosed -> DrawerSide -> DrawerTakeover -> DrawerClosed.
type ToggleDrawerEvent struct{}

func (ToggleDrawerEvent) workspaceEvent() {}

// SetDrawerEvent explicitly sets the drawer state. Invalid states are ignored.
type SetDrawerEvent struct {
	State DrawerState
}

func (SetDrawerEvent) workspaceEvent() {}

// EscEvent applies the workspace Escape precedence:
// modal -> detail -> drawer -> view stack.
type EscEvent struct{}

func (EscEvent) workspaceEvent() {}

// SetReadOnlyEvent updates the ReadOnly flag and recomputes effective
// Capabilities.
type SetReadOnlyEvent struct {
	ReadOnly bool
}

func (SetReadOnlyEvent) workspaceEvent() {}

// SetCapabilitiesEvent updates the base Capabilities and recomputes effective
// Capabilities under the current ReadOnly setting.
type SetCapabilitiesEvent struct {
	Capabilities Capabilities
}

func (SetCapabilitiesEvent) workspaceEvent() {}

// Effect is a closed sum type of declarative side effects emitted by Reduce.
type Effect interface {
	workspaceEffect()
}

// EffectSwitchView instructs the UI to display View.
type EffectSwitchView struct {
	View string
}

func (EffectSwitchView) workspaceEffect() {}

// EffectOpenDetail instructs the UI to open Page.
type EffectOpenDetail struct {
	Page string
}

func (EffectOpenDetail) workspaceEffect() {}

// EffectCloseDetail instructs the UI to close Page.
type EffectCloseDetail struct {
	Page string
}

func (EffectCloseDetail) workspaceEffect() {}

// EffectOpenModal instructs the UI to open Modal.
type EffectOpenModal struct {
	Modal string
}

func (EffectOpenModal) workspaceEffect() {}

// EffectCloseModal instructs the UI to close Modal.
type EffectCloseModal struct {
	Modal string
}

func (EffectCloseModal) workspaceEffect() {}

// EffectSetDrawer instructs the UI to transition the drawer to State.
type EffectSetDrawer struct {
	State DrawerState
}

func (EffectSetDrawer) workspaceEffect() {}

// EffectUpdateCapabilities instructs the UI to refresh key hints and chrome for
// the updated Capabilities and ReadOnly mode.
type EffectUpdateCapabilities struct {
	ReadOnly     bool
	Capabilities Capabilities
}

func (EffectUpdateCapabilities) workspaceEffect() {}

// Reduce is the pure workspace state-transition function. It never mutates cur
// and returns the next State along with any declarative Effects to execute.
func Reduce(cur State, ev Event) (State, []Effect) {
	if ev == nil {
		return cur, nil
	}

	next := cur.Clone()

	switch e := ev.(type) {
	case SwitchViewEvent:
		if e.View == "" {
			return cur, nil
		}
		if e.View == next.ActiveView && next.DetailPage == "" && next.Modal == "" {
			return cur, nil
		}
		var effects []Effect
		if next.Modal != "" {
			effects = append(effects, EffectCloseModal{Modal: next.Modal})
			next.Modal = ""
		}
		if next.DetailPage != "" {
			effects = append(effects, EffectCloseDetail{Page: next.DetailPage})
			next.DetailPage = ""
		}
		if next.ActiveView != "" && next.ActiveView != e.View {
			next.ViewStack = append(next.ViewStack, next.ActiveView)
		}
		next.ActiveView = e.View
		next.Revision++
		effects = append(effects, EffectSwitchView{View: e.View})
		return next, effects

	case OpenDetailEvent:
		if e.Page == "" || e.Page == next.DetailPage {
			return cur, nil
		}
		next.DetailPage = e.Page
		next.Revision++
		return next, []Effect{EffectOpenDetail{Page: e.Page}}

	case CloseDetailEvent:
		if next.DetailPage == "" {
			return cur, nil
		}
		closed := next.DetailPage
		next.DetailPage = ""
		next.Revision++
		return next, []Effect{EffectCloseDetail{Page: closed}}

	case OpenModalEvent:
		if e.Modal == "" || e.Modal == next.Modal {
			return cur, nil
		}
		next.Modal = e.Modal
		next.Revision++
		return next, []Effect{EffectOpenModal{Modal: e.Modal}}

	case CloseModalEvent:
		if next.Modal == "" {
			return cur, nil
		}
		closed := next.Modal
		next.Modal = ""
		next.Revision++
		return next, []Effect{EffectCloseModal{Modal: closed}}

	case ToggleDrawerEvent:
		switch next.Drawer {
		case DrawerClosed:
			next.Drawer = DrawerSide
		case DrawerSide:
			next.Drawer = DrawerTakeover
		default:
			next.Drawer = DrawerClosed
		}
		next.Revision++
		return next, []Effect{EffectSetDrawer{State: next.Drawer}}

	case SetDrawerEvent:
		if !e.State.Valid() || e.State == next.Drawer {
			return cur, nil
		}
		next.Drawer = e.State
		next.Revision++
		return next, []Effect{EffectSetDrawer{State: e.State}}

	case EscEvent:
		if next.Modal != "" {
			closed := next.Modal
			next.Modal = ""
			next.Revision++
			return next, []Effect{EffectCloseModal{Modal: closed}}
		}
		if next.DetailPage != "" {
			closed := next.DetailPage
			next.DetailPage = ""
			next.Revision++
			return next, []Effect{EffectCloseDetail{Page: closed}}
		}
		if next.Drawer != DrawerClosed {
			next.Drawer = DrawerClosed
			next.Revision++
			return next, []Effect{EffectSetDrawer{State: DrawerClosed}}
		}
		if len(next.ViewStack) > 0 {
			prev := next.ViewStack[len(next.ViewStack)-1]
			next.ViewStack = next.ViewStack[:len(next.ViewStack)-1]
			next.ActiveView = prev
			next.Revision++
			return next, []Effect{EffectSwitchView{View: prev}}
		}
		return cur, nil

	case SetReadOnlyEvent:
		nextCaps := next.baseCaps.Effective(e.ReadOnly)
		if next.ReadOnly == e.ReadOnly && next.Capabilities == nextCaps {
			return cur, nil
		}
		next.ReadOnly = e.ReadOnly
		next.Capabilities = nextCaps
		next.Revision++
		return next, []Effect{EffectUpdateCapabilities{
			ReadOnly:     next.ReadOnly,
			Capabilities: next.Capabilities,
		}}

	case SetCapabilitiesEvent:
		nextCaps := e.Capabilities.Effective(next.ReadOnly)
		if next.baseCaps == e.Capabilities && next.Capabilities == nextCaps {
			return cur, nil
		}
		next.baseCaps = e.Capabilities
		next.Capabilities = nextCaps
		next.Revision++
		return next, []Effect{EffectUpdateCapabilities{
			ReadOnly:     next.ReadOnly,
			Capabilities: next.Capabilities,
		}}

	default:
		return cur, nil
	}
}
