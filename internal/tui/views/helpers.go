package views

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/tui/theme"
)

// ReadOnlyMessage is shown instead of attempting a cancel or terminate when the
// profile is read-only. The db layer refuses the signal regardless; this is
// what the user sees.
const ReadOnlyMessage = "profile is read-only: cancel and terminate are disabled"

// restoreRow returns the table row to select after a redraw of n data rows: the
// row now holding the identity that was selected before (want, when have),
// and only when that is gone the old row index clamped to the table. Selecting
// by index would leave the cursor on whatever row slid into that place, which
// is how a key pressed a moment later could signal a different session than
// the one the user was looking at. 0 means select nothing.
func restoreRow[K comparable](old int, have bool, want K, n int, key func(i int) K) int {
	if have {
		for i := 0; i < n; i++ {
			if key(i) == want {
				return i + 1
			}
		}
	}
	if n == 0 || old < 1 {
		return 0
	}
	return min(old, n)
}

// formatSize converts bytes to a human-readable string (B, KB, MB, GB, TB).
func formatSize(bytes int64) string {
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

// FormatDuration formats a duration into a concise human-readable string.
// Exported for use by the app-level header.
func FormatDuration(d time.Duration) string {
	return formatDuration(d)
}

func formatDuration(d time.Duration) string {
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

// timeAgo returns "never" for nil, or a relative time string for non-nil.
func timeAgo(t *time.Time) string {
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

// truncate shortens a string to maxLen, appending "..." if truncated.
func truncate(s string, maxLen int) string {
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

// countStatements counts the number of SQL statements in a query string
// by splitting on semicolons and filtering out empty/whitespace-only parts.
func countStatements(query string) int {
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

// violationCell is a violation's table cell text: its rule and icon, escaped,
// since table cells parse style tags and an icon like [T] is one.
func violationCell(v rules.Violation) string {
	return tview.Escape(v.RuleName + " " + violationIcon(v))
}

// violationIcon returns a short indicator for the violation status.
func violationIcon(v rules.Violation) string {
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
		}
		if v.ActionGated {
			return "[A]" // another gated action, sent
		}
		return "[L]"
	case rules.EventClosed:
		return "[-]"
	default:
		return "[!]"
	}
}

// violationColor returns the color for a violation indicator cell.
func violationColor(pids map[int]rules.Violation, pid int) tcell.Color {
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

// boolIcon returns a check or cross mark for a boolean.
func boolIcon(b bool) string {
	if b {
		return "\u2713"
	}
	return "\u2717"
}

// formatMillis renders a duration given in milliseconds (as pg_stat_statements
// reports it) with enough precision that a 0.05ms statement is not "0ms".
func formatMillis(ms float64) string {
	switch {
	case ms < 10:
		return fmt.Sprintf("%.2fms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0fms", ms)
	default:
		return formatDuration(time.Duration(ms * float64(time.Millisecond)))
	}
}

// collapseSpace collapses every run of whitespace, newlines included, to one space.
func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// reselect puts the cursor back on the row a refresh or filter change moved:
// the row whose key equals prevKey if it is still shown, else the old row
// position if that still exists. keys[i] is the key of table row i+1.
func reselect(t *tview.Table, prevRow int, prevKey string, keys []string) {
	if prevKey != "" {
		for i, k := range keys {
			if k == prevKey {
				t.Select(i+1, 0)
				return
			}
		}
	}
	if prevRow > 0 && prevRow < t.GetRowCount() {
		t.Select(prevRow, 0)
	}
}

var colorMuted = tcell.NewRGBColor(0x80, 0x80, 0x80)

// noteRow fills the first body row with a muted, unselectable message.
func noteRow(t *tview.Table, text string) {
	t.SetCell(1, 0, tview.NewTableCell(text).
		SetTextColor(colorMuted).
		SetSelectable(false).
		SetExpansion(1))
}
