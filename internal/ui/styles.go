package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	borderActive    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("62"))
	borderInactive  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240"))
	titleStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230"))
	plainStyle      = lipgloss.NewStyle()
	dirStyle        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	linkStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("51"))
	selStyle        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	dimStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	errStyle        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203"))
	okStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	keyStyle        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	matchStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("214"))
	otherMatchStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("230")).Background(lipgloss.Color("94"))
	dialogStyle     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("205")).Padding(0, 1)

	cursorBgActive   = lipgloss.Color("62")
	cursorBgInactive = lipgloss.Color("237")
)

func padRight(s string, w int) string {
	if d := w - ansi.StringWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func padLeft(s string, w int) string {
	if d := w - ansi.StringWidth(s); d > 0 {
		return strings.Repeat(" ", d) + s
	}
	return s
}

// truncLeft keeps the end of s, which is the interesting part of a path.
func truncLeft(s string, w int) string {
	sw := ansi.StringWidth(s)
	if sw <= w {
		return s
	}
	if w <= 1 {
		return "…"
	}
	return ansi.TruncateLeft(s, sw-w+1, "…")
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// hints renders "key label" pairs and drops pairs that do not fit.
func hints(width int, pairs ...string) string {
	var b strings.Builder
	used := 0
	for i := 0; i+1 < len(pairs); i += 2 {
		part := keyStyle.Render(pairs[i]) + " " + dimStyle.Render(pairs[i+1]) + "  "
		w := ansi.StringWidth(part)
		if used+w > width {
			break
		}
		b.WriteString(part)
		used += w
	}
	return b.String()
}
