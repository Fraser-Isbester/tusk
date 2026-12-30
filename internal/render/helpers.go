package render

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"

	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/theme"
)

// ColorMuted is the grey of text that is there to explain, not to be read as
// data: notes in an empty table, values the server withheld.
var ColorMuted = tcell.NewRGBColor(0x80, 0x80, 0x80)

// FormatSize converts bytes to a human-readable string (B, KB, MB, GB, TB).
func FormatSize(bytes int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	switch {
	case bytes >= tb:
		return fmt.Sprintf("%.1f TB", float64(bytes)/float64(tb))
	case bytes >= gb:
		return fmt.Sprintf("%.1f GB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	if d < time.Hour {
		m := int(d.Minutes())
		s := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm%ds", m, s)
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	return fmt.Sprintf("%dh%dm", h, m)
}

// TimeAgo returns "never" for nil, or a relative time string for non-nil.
func TimeAgo(t *time.Time) string {
	if t == nil {
		return "never"
	}
	d := time.Since(*t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		days := int(d.Hours()) / 24
		return fmt.Sprintf("%dd ago", days)
	}
}

// Truncate shortens a string to maxLen, appending "..." if truncated.
func Truncate(s string, maxLen int) string {
	// Count runes, not bytes: a byte cut can land inside a multi-byte
	// character and hand tview invalid UTF-8.
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-3]) + "..."
}

// CountStatements counts the number of SQL statements in a query string
// by splitting on semicolons and filtering out empty/whitespace-only parts.
func CountStatements(query string) int {
	count := 0
	for _, s := range strings.Split(query, ";") {
		if strings.TrimSpace(s) != "" {
			count++
		}
	}
	if count == 0 {
		count = 1
	}
	return count
}

// ViolationIcon returns a short indicator for the violation status.
func ViolationIcon(v rules.Violation) string {
	last := v.LastEvent()
	switch last.Kind {
	case rules.EventError:
		return "[E]"
	case rules.EventSent:
		switch v.ActionName {
		case "terminate":
			return "[T]"
		case "cancel":
			return "[C]"
		default:
			return "[L]"
		}
	case rules.EventClosed:
		return "[-]"
	default:
		return "[!]"
	}
}

// ViolationColor returns the color for a violation indicator cell.
func ViolationColor(pids map[int]rules.Violation, pid int) tcell.Color {
	v, ok := pids[pid]
	if !ok {
		return theme.ColorFg
	}
	last := v.LastEvent()
	if last.Kind == rules.EventSent || last.Kind == rules.EventError {
		return theme.ColorRed
	}
	return theme.ColorYellow
}

// BoolIcon returns a check or cross mark for a boolean.
func BoolIcon(b bool) string {
	if b {
		return "\u2713"
	}
	return "\u2717"
}

// FormatMillis renders a duration given in milliseconds (as pg_stat_statements
// reports it) with enough precision that a 0.05ms statement is not "0ms".
func FormatMillis(ms float64) string {
	switch {
	case ms < 10:
		return fmt.Sprintf("%.2fms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0fms", ms)
	default:
		return FormatDuration(time.Duration(ms * float64(time.Millisecond)))
	}
}

// CollapseSpace collapses every run of whitespace, newlines included, to one space.
func CollapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func OrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// EscapeTags makes s render verbatim wherever tview parses tags (dynamic-color
// text views and table cells). Each grapheme that starts with '[' is followed
// by "[:]", a tag that sets nothing: the '[' can't open a tag because the next
// byte is '[', and "[:]" itself is consumed as a no-op. Stepping by grapheme,
// as tview does, keeps a combining mark after '[' attached to it. tview.Escape
// is not enough here: it only covers style-tag characters, so URL tags like
// '[:::https://x]', and text that already looks like an escaped tag, still
// lose characters.
func EscapeTags(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	var (
		b     strings.Builder
		c     string
		state = -1
	)
	for s != "" {
		c, s, _, state = uniseg.StepString(s, state)
		b.WriteString(c)
		if c[0] == '[' { // tview only reads a tag from a grapheme starting with '['.
			b.WriteString("[:]")
		}
	}
	return b.String()
}
