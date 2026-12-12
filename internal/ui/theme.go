package ui

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Colors. theme picks "dark" (default) or "light", the [colors] table of the
// config changes single roles. A color is an ANSI 256 number ("39") or hex
// ("#5f87ff").

var themes = map[string]map[string]string{
	"dark": {
		"border":          "62",
		"border_inactive": "240",
		"title":           "230",
		"dir":             "39",
		"link":            "51",
		"marked":          "214",
		"dim":             "244",
		"error":           "203",
		"ok":              "114",
		"key":             "212",
		"match":           "214",
		"match_text":      "0",
		"other_match":     "94",
		"other_text":      "230",
		"dialog":          "205",
		"cursor":          "62",
		"cursor_inactive": "237",
		"tab":             "230",
		"tab_text":        "0",
	},
	"light": {
		"border":          "25",
		"border_inactive": "248",
		"title":           "17",
		"dir":             "25",
		"link":            "30",
		"marked":          "166",
		"dim":             "242",
		"error":           "160",
		"ok":              "28",
		"key":             "127",
		"match":           "220",
		"match_text":      "0",
		"other_match":     "223",
		"other_text":      "0",
		"dialog":          "127",
		"cursor":          "153",
		"cursor_inactive": "254",
		"tab":             "25",
		"tab_text":        "231",
	},
}

var colorRe = regexp.MustCompile(`^([0-9]{1,3}|#[0-9a-fA-F]{6})$`)

// applyTheme sets the styles from theme and overrides. Unknown names and bad
// colors are reported, everything else still applies.
func applyTheme(theme string, overrides map[string]string) error {
	var problems []string
	if theme == "" {
		theme = "dark"
	}
	base, ok := themes[theme]
	if !ok {
		problems = append(problems, fmt.Sprintf("theme %q does not exist (dark, light)", theme))
		base = themes["dark"]
	}
	c := make(map[string]string, len(base))
	for k, v := range base {
		c[k] = v
	}
	names := make([]string, 0, len(overrides))
	for k := range overrides {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := strings.TrimSpace(overrides[k])
		switch _, known := base[k]; {
		case !known:
			problems = append(problems, fmt.Sprintf("unknown color %q", k))
		case !colorRe.MatchString(v):
			problems = append(problems, fmt.Sprintf("%s: %q is not a color (0–255 or #rrggbb)", k, v))
		default:
			c[k] = v
		}
	}
	col := func(k string) lipgloss.Color { return lipgloss.Color(c[k]) }

	borderActive = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(col("border"))
	borderInactive = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(col("border_inactive"))
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(col("title"))
	dirStyle = lipgloss.NewStyle().Bold(true).Foreground(col("dir"))
	linkStyle = lipgloss.NewStyle().Foreground(col("link"))
	selStyle = lipgloss.NewStyle().Bold(true).Foreground(col("marked"))
	dimStyle = lipgloss.NewStyle().Foreground(col("dim"))
	errStyle = lipgloss.NewStyle().Bold(true).Foreground(col("error"))
	okStyle = lipgloss.NewStyle().Foreground(col("ok"))
	keyStyle = lipgloss.NewStyle().Bold(true).Foreground(col("key"))
	matchStyle = lipgloss.NewStyle().Bold(true).Foreground(col("match_text")).Background(col("match"))
	otherMatchStyle = lipgloss.NewStyle().Foreground(col("other_text")).Background(col("other_match"))
	dialogStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(col("dialog")).Padding(0, 1)
	cursorBgActive = col("cursor")
	cursorBgInactive = col("cursor_inactive")
	tabStyle = lipgloss.NewStyle().Bold(true).Foreground(col("tab_text")).Background(col("tab"))
	tabDotStyle = selStyle

	if len(problems) > 0 {
		return fmt.Errorf("config colors: %s", strings.Join(problems, "; "))
	}
	return nil
}
