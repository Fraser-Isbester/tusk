package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
	"github.com/fraser-isbester/tusk/internal/tui/views"
	"github.com/fraser-isbester/tusk/internal/tui/workspace"
)

const (
	// CompactHeaderHeight is the constant row count of the compact 3-line header.
	CompactHeaderHeight = 3
	// ExpandedHeaderHeight is the row count of the expanded detailed header.
	ExpandedHeaderHeight = 8
	// HeaderWordmark is the name drawn at the right edge of line 1 in compact mode.
	HeaderWordmark = "TUSK"

	headerBarWidth = 6
	headerMeterOn  = "█"
	headerMeterOff = "░"
	headerGap      = 2
	headerRightGap = 3
	headerEllipsis = "…"
)

// HeaderHeight returns the height in terminal rows for the given header mode.
func HeaderHeight(expanded bool) int {
	if expanded {
		return ExpandedHeaderHeight
	}
	return CompactHeaderHeight
}

// HeaderState holds all data required to render the Tusk header in either
// compact (3-line) or expanded (8-line) mode. It is a pure value type so
// header layout can be tested deterministically at any width.
type HeaderState struct {
	// Identity and access
	Profile      string
	ProfileColor tcell.Color
	Database     string
	User         string
	ReadOnly     bool

	// Status badges
	Demo   bool
	Paused bool
	Health health.Status
	Now    time.Time

	// Operational metrics
	ServerVersion string
	ServerUptime  time.Duration
	ActiveConns   int
	BlockedConns  int
	IdleConns     int
	IdleTxnConns  int
	TotalConns    int
	MaxConns      int
	CacheHitRatio float64 // 0..1; 0 means unknown
	TPS           int64   // <=0 means unknown
	Refresh       time.Duration

	// Contextual keys and mode
	ActiveView string
	Caps       workspace.Capabilities
	Expanded   bool

	// Optional transient message replacing keys on the bottom line.
	Message      string
	MessageColor string
}

// RenderHeader formats the header for width columns in compact (3-line) or
// expanded (8-line) mode. Every returned line fits within width visual columns
// without wrapping.
func RenderHeader(state HeaderState, width int) string {
	if width <= 0 {
		width = 120
	}
	var lines []string
	if state.Expanded {
		lines = renderExpandedHeader(state, width)
	} else {
		compact := renderCompactHeader(state, width)
		lines = compact[:]
	}
	for i, l := range lines {
		lines[i] = headerClip(l, width)
	}
	return strings.Join(lines, "\n")
}

// headerTagRe matches the style tags the header writes ([fg::attr],
// [fg:bg:attr] and their resets), and headerEscapedRe a bracket sequence
// escaped by tview.Escape, which must not be cut in half: "[RO[]" shows "[RO]".
var (
	headerTagRe     = regexp.MustCompile(`^\[[a-zA-Z0-9#-]*:[a-zA-Z0-9#-]*:[a-zA-Z-]*\]`)
	headerEscapedRe = regexp.MustCompile(`^\[[^\[\]]*\[+\]`)
)

// headerClip cuts a tagged line to maxWidth visual columns, ending it in an
// ellipsis. Tags take no room and are kept whole.
func headerClip(s string, maxWidth int) string {
	if headerTextWidth(s) <= maxWidth {
		return s
	}
	limit := maxWidth - uniseg.StringWidth(headerEllipsis)
	var b strings.Builder
	for w := 0; s != ""; {
		if tag := headerTagRe.FindString(s); tag != "" {
			b.WriteString(tag)
			s = s[len(tag):]
			continue
		}
		unit := headerEscapedRe.FindString(s)
		if unit == "" {
			unit, _, _, _ = uniseg.FirstGraphemeClusterInString(s, -1)
		}
		if w += headerTextWidth(unit); w > limit {
			break
		}
		b.WriteString(unit)
		s = s[len(unit):]
	}
	return b.String() + headerEllipsis + "[-:-:-]"
}

// headerPalette holds the tview color tags used by the header.
type headerPalette struct {
	fg, muted, accent, label, key string
	good, warn, bad               string
}

func defaultHeaderPalette() headerPalette {
	return headerPalette{
		fg:     "#D0D0D0",
		muted:  "#808080",
		accent: "#00D7FF",
		label:  "#D78700",
		key:    "#D78700",
		good:   "#00D700",
		warn:   "#FFD700",
		bad:    "#FF5F5F",
	}
}

func headerTagged(color, style, text string) string {
	if text == "" {
		return ""
	}
	return fmt.Sprintf("[%s::%s]%s[-::-]", color, style, text)
}

func headerTextWidth(s string) int {
	return tview.TaggedStringWidth(s)
}

func headerTruncate(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if uniseg.StringWidth(s) <= maxWidth {
		return s
	}
	ellW := uniseg.StringWidth(headerEllipsis)
	if maxWidth <= ellW {
		return headerEllipsis
	}
	limit := maxWidth - ellW
	var b strings.Builder
	w := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		gw := uniseg.StringWidth(g.Str())
		if w+gw > limit {
			break
		}
		b.WriteString(g.Str())
		w += gw
	}
	b.WriteString(headerEllipsis)
	return b.String()
}

// headerCand is a single layout candidate for one header line.
type headerCand struct {
	l, m, r string
	cut     bool
}

func (c *headerCand) need() int {
	n := headerTextWidth(c.l)
	if c.m != "" {
		n += headerGap + headerTextWidth(c.m)
	}
	if c.r != "" {
		n += headerGap + headerTextWidth(c.r)
	}
	return n
}

func pickHeaderCand(cc []headerCand, width, from int) headerCand {
	if len(cc) == 0 {
		return headerCand{}
	}
	if from >= len(cc) {
		from = len(cc) - 1
	}
	for i := from; i < len(cc); i++ {
		if cc[i].need() <= width {
			return cc[i]
		}
	}
	return cc[len(cc)-1]
}

func headerRightNeed(rw int) int {
	if rw == 0 {
		return 0
	}
	return headerGap + rw
}

func placeHeaderCand(c headerCand, width, col int) string {
	lw, mw, rw := headerTextWidth(c.l), headerTextWidth(c.m), headerTextWidth(c.r)
	var b strings.Builder
	b.WriteString(c.l)
	at := lw
	if c.m != "" {
		start := max(lw+headerGap, col)
		if start+mw+headerRightNeed(rw) > width {
			start = max(lw+headerGap, width-mw-headerRightNeed(rw))
		}
		if start >= at && start+mw <= width {
			b.WriteString(strings.Repeat(" ", start-at))
			b.WriteString(c.m)
			at = start + mw
		}
	}
	if c.r != "" && at+rw <= width {
		pad := max(0, width-rw-at)
		b.WriteString(strings.Repeat(" ", pad))
		b.WriteString(c.r)
	}
	return b.String()
}

// ----------------------------------------------------------------- compact mode

func renderCompactHeader(state HeaderState, width int) [CompactHeaderHeight]string {
	p := defaultHeaderPalette()

	l3 := pickHeaderCand(compactLine3(&p, state, width), width, 0)
	from1 := 0
	if l3.cut {
		from1 = 1
	}
	l1 := pickHeaderCand(compactLine1(&p, state, width), width, from1)
	l2 := pickHeaderCand(compactLine2(&p, state, width), width, 0)

	// Align line 1's meter block toward the right, separated from the wordmark.
	mw := headerTextWidth(l1.m)
	rw := headerTextWidth(l1.r)
	col := max(0, width-mw)
	if rw > 0 {
		col = max(0, width-mw-rw-headerRightGap)
	}
	if l1.m != "" {
		col = max(col, headerTextWidth(l1.l)+headerGap)
		col = min(col, width-mw-headerRightNeed(rw))
	}

	return [CompactHeaderHeight]string{
		placeHeaderCand(l1, width, col),
		placeHeaderCand(l2, width, 0),
		placeHeaderCand(l3, width, 0),
	}
}

func compactLine1(p *headerPalette, s HeaderState, width int) []headerCand {
	mark := compactWordmark(p, s)
	metersFull := compactMeters(p, s, true)
	metersNum := compactMeters(p, s, false)

	idFull := compactIdentity(p, s, true)
	idCompact := compactIdentity(p, s, false)

	cc := make([]headerCand, 0, 7)
	cc = append(cc,
		headerCand{l: idFull, m: metersFull, r: mark},
		headerCand{l: idFull, m: metersNum, r: mark},
		headerCand{l: idFull, m: metersNum},
		headerCand{l: idFull, r: mark},
		headerCand{l: idCompact, r: mark},
		headerCand{l: idCompact},
	)

	// Last resort: truncate the profile/database label to fit width.
	name := s.Profile
	if name == "" {
		name = "?"
	}
	badge := compactAccessBadge(p, s.ReadOnly)
	room := max(4, width-headerTextWidth(badge)-1)
	cut := headerTruncate(name, room)
	cc = append(cc, headerCand{
		l: headerTagged(p.accent, "b", tview.Escape(cut)) + " " + badge,
	})
	return cc
}

func compactWordmark(p *headerPalette, s HeaderState) string {
	color := p.accent
	switch {
	case s.Health.State == health.Disconnected:
		color = p.bad
	case s.Health.State == health.Degraded || s.Paused:
		color = p.warn
	}
	return headerTagged(color, "b", HeaderWordmark)
}

func compactAccessBadge(p *headerPalette, readOnly bool) string {
	if readOnly {
		return headerTagged(p.warn, "b", tview.Escape("[RO]"))
	}
	return headerTagged(p.muted, "", tview.Escape("[RW]"))
}

func compactProfileChip(p *headerPalette, profile string, color tcell.Color) string {
	if profile == "" {
		profile = "?"
	}
	if color != tcell.ColorDefault && color != 0 {
		return fmt.Sprintf("[%s:%s:b] %s [-:-:-]", theme.ContrastFg(color), theme.Hex(color), tview.Escape(profile))
	}
	return headerTagged(p.accent, "b", tview.Escape(profile))
}

func compactIdentity(p *headerPalette, s HeaderState, includeBadges bool) string {
	var parts []string
	parts = append(parts, compactProfileChip(p, s.Profile, s.ProfileColor))
	if s.Database != "" {
		parts = append(parts, headerTagged(p.muted, "", "·")+" "+headerTagged(p.fg, "", tview.Escape(s.Database)))
	}
	parts = append(parts, compactAccessBadge(p, s.ReadOnly))
	if includeBadges {
		if s.Demo {
			parts = append(parts, "[#000000:#D78700:b] DEMO [-:-:-]")
		}
		if s.Paused {
			parts = append(parts, "[#000000:#FFD700:b] PAUSED [-:-:-]")
		}
		if hb := compactHealthBadge(s.Health); hb != "" {
			parts = append(parts, hb)
		}
	}
	return strings.Join(parts, " ")
}

func compactHealthBadge(st health.Status) string {
	switch st.State {
	case health.Disconnected:
		return "[#FFFFFF:#D70000:b] DISCONNECTED [-:-:-]"
	case health.Degraded:
		return "[#000000:#FFD700:b] DEGRADED [-:-:-]"
	default:
		return ""
	}
}

func compactMeters(p *headerPalette, s HeaderState, withBar bool) string {
	var parts []string
	if s.MaxConns > 0 {
		used := s.TotalConns
		if used == 0 {
			used = s.ActiveConns + s.IdleConns + s.IdleTxnConns
		}
		color := connMeterColor(p, used, s.MaxConns)
		if withBar {
			parts = append(parts, fmt.Sprintf("%s %s %s",
				headerTagged(p.muted, "", "Conns"),
				headerMeter(p, color, used, s.MaxConns),
				headerTagged(color, "", fmt.Sprintf("%d/%d", used, s.MaxConns)),
			))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s",
				headerTagged(p.muted, "", "Conns"),
				headerTagged(color, "", fmt.Sprintf("%d/%d", used, s.MaxConns)),
			))
		}
	}
	if s.CacheHitRatio > 0 {
		pct := s.CacheHitRatio * 100
		color := cacheColor(p, pct)
		parts = append(parts, fmt.Sprintf("%s %s",
			headerTagged(p.muted, "", "Cache"),
			headerTagged(color, "", fmt.Sprintf("%.1f%%", pct)),
		))
	}
	return strings.Join(parts, "   ")
}

func connMeterColor(p *headerPalette, used, total int) string {
	if total <= 0 {
		return p.good
	}
	pct := used * 100 / total
	switch {
	case pct >= 90:
		return p.bad
	case pct >= 70:
		return p.warn
	default:
		return p.good
	}
}

func cacheColor(p *headerPalette, pct float64) string {
	switch {
	case pct < 95:
		return p.bad
	case pct < 99:
		return p.warn
	default:
		return p.good
	}
}

// headerMeter draws a fixed-width visual bar: [████░░].
// It is full only at total and empty only at 0, so small usage is visible.
func headerMeter(p *headerPalette, color string, v, total int) string {
	if total <= 0 {
		total = 1
	}
	v = min(max(v, 0), total)
	n := v * headerBarWidth / total
	if v > 0 {
		n = max(n, 1)
	}
	if v < total {
		n = min(n, headerBarWidth-1)
	}
	return headerTagged(p.muted, "", tview.Escape("[")) +
		headerTagged(color, "b", strings.Repeat(headerMeterOn, n)) +
		headerTagged(p.muted, "", strings.Repeat(headerMeterOff, headerBarWidth-n)) +
		headerTagged(p.muted, "", tview.Escape("]"))
}

// ----------------------------------------------------------------- line 2

func compactLine2(p *headerPalette, s HeaderState, width int) []headerCand {
	sep := " " + headerTagged(p.muted, "", "·") + " "

	ver := ""
	if s.ServerVersion != "" {
		ver = headerTagged(p.fg, "", tview.Escape(s.ServerVersion))
	}
	connsLong := connBreakdown(p, s, false)
	connsShort := connBreakdown(p, s, true)

	tps := ""
	if s.TPS > 0 {
		tps = headerTagged(p.muted, "", "TPS") + " " + headerTagged(p.fg, "", fmt.Sprintf("%d/s", s.TPS))
	}
	uptime := ""
	if s.ServerUptime > 0 {
		uptime = headerTagged(p.muted, "", "Uptime") + " " + headerTagged(p.fg, "", views.FormatDuration(s.ServerUptime))
	}
	refresh := ""
	if s.Refresh > 0 {
		refresh = headerTagged(p.muted, "", "Refresh") + " " + headerTagged(p.fg, "", s.Refresh.String())
	}

	join := func(items ...string) string {
		nonEmpty := make([]string, 0, len(items))
		for _, it := range items {
			if it != "" {
				nonEmpty = append(nonEmpty, it)
			}
		}
		return strings.Join(nonEmpty, sep)
	}

	cc := make([]headerCand, 0, 7)
	cc = append(cc,
		headerCand{l: join(ver, connsLong, tps, uptime, refresh)},
		headerCand{l: join(ver, connsLong, tps, uptime)},
		headerCand{l: join(ver, connsLong, tps)},
		headerCand{l: join(ver, connsLong)},
		headerCand{l: join(ver, connsShort)},
		headerCand{l: connsShort},
	)

	// Last resort: truncate plain connection summary to fit width.
	plain := fmt.Sprintf("%d active", s.ActiveConns)
	cc = append(cc, headerCand{
		l: headerTagged(p.good, "", headerTruncate(plain, width)),
	})
	return cc
}

func connBreakdown(p *headerPalette, s HeaderState, short bool) string {
	sep := " " + headerTagged(p.muted, "", "·") + " "
	parts := []string{
		headerTagged(p.good, "", fmt.Sprintf("%d active", s.ActiveConns)),
	}
	if s.BlockedConns > 0 {
		parts = append(parts, headerTagged(p.bad, "b", fmt.Sprintf("%d blocked", s.BlockedConns)))
	}
	if !short && s.IdleConns > 0 {
		parts = append(parts, headerTagged(p.warn, "", fmt.Sprintf("%d idle", s.IdleConns)))
	}
	if s.IdleTxnConns > 0 {
		label := "idle-in-txn"
		if short {
			label = "idle-txn"
		}
		parts = append(parts, headerTagged(p.bad, "", fmt.Sprintf("%d %s", s.IdleTxnConns, label)))
	}
	return strings.Join(parts, sep)
}

// ----------------------------------------------------------------- line 3

func compactLine3(p *headerPalette, s HeaderState, width int) []headerCand {
	if s.Message != "" {
		color := s.MessageColor
		if color == "" {
			color = p.accent
		}
		msg := headerTruncate(s.Message, width)
		return []headerCand{
			{l: headerTagged(color, "b", tview.Escape(msg))},
		}
	}

	toggleLabel := "more"
	if s.Expanded {
		toggleLabel = "less"
	}
	toggleHint := headerKeyText(p, "<ctrl-e>", toggleLabel)
	agentHint := headerKeyText(p, "<ctrl-y>", "agent")

	hints := workspace.KeyHints(s.ActiveView, s.Caps)
	tail := []string{agentHint, toggleHint}

	keysLine := func(n int, withAgent bool) string {
		parts := make([]string, 0, n+2)
		for _, h := range hints[:n] {
			parts = append(parts, headerKeyText(p, h.Key, h.Label))
		}
		if withAgent {
			parts = append(parts, tail...)
		} else {
			parts = append(parts, toggleHint)
		}
		return strings.Join(parts, "  ")
	}

	var cc []headerCand
	// Drop view keys from the right first; keep agent + toggle.
	for n := len(hints); n >= 0; n-- {
		cc = append(cc, headerCand{
			l:   keysLine(n, true),
			cut: n < len(hints),
		})
	}
	// If even agent + toggle doesn't fit, keep toggle alone.
	cc = append(cc, headerCand{l: toggleHint, cut: true})
	return cc
}

func headerKeyText(p *headerPalette, key, label string) string {
	return headerTagged(p.key, "b", tview.Escape(key)) + " " + headerTagged(p.fg, "", tview.Escape(label))
}

// ----------------------------------------------------------------- expanded mode

func renderExpandedHeader(s HeaderState, width int) []string {
	p := defaultHeaderPalette()

	uptimeStr := "--"
	if s.ServerUptime > 0 {
		uptimeStr = views.FormatDuration(s.ServerUptime)
	}
	cacheStr := "--"
	if s.CacheHitRatio > 0 {
		pct := s.CacheHitRatio * 100
		cacheStr = headerTagged(cacheColor(&p, pct), "", fmt.Sprintf("%.2f%%", pct))
	}
	tpsStr := "--"
	if s.TPS > 0 {
		tpsStr = fmt.Sprintf("%d/s", s.TPS)
	}
	refreshStr := "--"
	if s.Refresh > 0 {
		refreshStr = s.Refresh.String()
	}

	verLine := fmt.Sprintf(" %s      %s", headerTagged(p.accent, "b", "Tusk"), headerTagged(p.fg, "", tview.Escape(s.ServerVersion)))
	if badges := expandedBadges(&p, s); badges != "" {
		verLine += "  " + badges
	}

	profileLine := fmt.Sprintf(" %s %s", headerTagged(p.label, "", "Profile:"), compactProfileChip(&p, s.Profile, s.ProfileColor))
	if s.Database != "" {
		profileLine += " " + headerTagged(p.muted, "", "·") + " " + headerTagged(p.fg, "", tview.Escape(s.Database))
	}
	profileLine += " " + compactAccessBadge(&p, s.ReadOnly)

	userLine := fmt.Sprintf(" %s    %s", headerTagged(p.label, "", "User:"), headerTagged(p.fg, "", tview.Escape(s.User)))
	uptimeLine := fmt.Sprintf(" %s  %s", headerTagged(p.label, "", "Uptime:"), headerTagged(p.fg, "", uptimeStr))

	connsDetail := connBreakdown(&p, s, false)
	if s.MaxConns > 0 {
		used := s.TotalConns
		if used == 0 {
			used = s.ActiveConns + s.IdleConns + s.IdleTxnConns
		}
		connsDetail = headerMeter(&p, connMeterColor(&p, used, s.MaxConns), used, s.MaxConns) + " " + connsDetail + fmt.Sprintf(" (max: %d)", s.MaxConns)
	}
	connsLine := fmt.Sprintf(" %s   %s", headerTagged(p.label, "", "Conns:"), connsDetail)

	cacheLine := fmt.Sprintf(" %s   %s   %s %s",
		headerTagged(p.label, "", "Cache:"), cacheStr,
		headerTagged(p.label, "", "TPS:"), headerTagged(p.fg, "", tpsStr),
	)
	refreshLine := fmt.Sprintf(" %s %s", headerTagged(p.label, "", "Refresh:"), headerTagged(p.fg, "", refreshStr))

	keysCand := pickHeaderCand(compactLine3(&p, s, width), width, 0)
	keysLine := placeHeaderCand(keysCand, width, 0)

	logo := [ExpandedHeaderHeight]string{
		"",
		headerTagged(p.accent, "", ` _______ _     _ _______ _     _`),
		headerTagged(p.accent, "", `    |    |     | |______ |____/ `),
		headerTagged(p.accent, "", `    |    |_____| ______| |    \_`),
		"",
		"",
		"",
		"",
	}
	const logoWidth = 32

	leftLines := [ExpandedHeaderHeight]string{
		verLine,
		profileLine,
		userLine,
		uptimeLine,
		connsLine,
		cacheLine,
		refreshLine,
		keysLine,
	}

	out := make([]string, ExpandedHeaderHeight)
	for i := 0; i < ExpandedHeaderHeight; i++ {
		left := leftLines[i]
		lw := headerTextWidth(left)
		if logo[i] != "" && lw+headerGap+logoWidth <= width {
			pad := width - lw - logoWidth
			out[i] = left + strings.Repeat(" ", pad) + logo[i]
		} else {
			out[i] = left
		}
	}
	return out
}

func expandedBadges(p *headerPalette, s HeaderState) string {
	var parts []string
	if s.Demo {
		parts = append(parts, "[#000000:#D78700:b] DEMO [-:-:-]")
	}
	if s.Paused {
		parts = append(parts, "[#000000:#FFD700:b] PAUSED [-:-:-]")
	}
	if hb := compactHealthBadge(s.Health); hb != "" {
		parts = append(parts, hb)
	}
	return strings.Join(parts, " ")
}
