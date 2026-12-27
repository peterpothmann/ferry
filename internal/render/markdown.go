package render

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/x/ansi"
)

// IsMarkdown reports a Markdown file by its name.
func IsMarkdown(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return true
	}
	return false
}

// Markdown renders a Markdown file the way it looks on GitHub, in terminal
// colors: headings, lists, tables, quotes, code blocks with highlighting,
// paragraphs wrapped at width columns. light picks the colors for a light
// background. A binary file or a failure gives the usual Render.
func Markdown(name string, data []byte, style string, width int, light bool) Document {
	probe := data
	if len(probe) > 8000 {
		probe = probe[:8000]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return Render(name, data, style, false)
	}
	var notes []string
	text := string(data)
	if strings.Contains(text, "\r\n") {
		notes = append(notes, "CRLF (Windows line endings)")
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	text = joinListLines(text)
	st := styles.DarkStyle
	if light {
		st = styles.LightStyle
	}
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle(st), glamour.WithWordWrap(max(width, 20)))
	if err != nil {
		return Render(name, data, style, false)
	}
	out, err := r.Render(text)
	if err != nil {
		return Render(name, data, style, false)
	}
	lines := strings.Split(strings.TrimRight(out, "\n "), "\n")
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[0])) == "" { // glamour starts with an empty line
		lines = lines[1:]
	}
	plain := stripAll(lines)
	for i, l := range lines { // glamour fills every line with spaces to the full width
		plain[i] = strings.TrimRight(plain[i], " ")
		l = ansi.Truncate(l, ansi.StringWidth(plain[i]), "") + "\x1b[0m"
		l = emptySGR.ReplaceAllString(l, "\x1b[0m") // colors around nothing, left from the padding
		lines[i] = resets.ReplaceAllString(l, "\x1b[0m")
	}
	return Document{Kind: "Markdown", Notes: notes, Lines: lines, Plain: plain}
}

var (
	emptySGR   = regexp.MustCompile(`(?:\x1b\[[0-9;]*m)+\x1b\[0m`)
	resets     = regexp.MustCompile(`(?:\x1b\[0m)+`)
	listItem   = regexp.MustCompile(`^\s*([-*+]|\d{1,9}[.)])\s+\S`)
	blockStart = regexp.MustCompile(`^\s*([-*+]\s|\d{1,9}[.)]\s|#|>|\||` + "```" + `|~~~|<|$)`)
	fence      = regexp.MustCompile(`^\s*(` + "```" + `|~~~)`)
)

// joinListLines joins the lines of a list item that is written over several
// lines into one. glamour wraps paragraphs itself but keeps the line breaks
// inside list items, so a list written at 80 columns would break twice.
// Code blocks and hard line breaks (two spaces or a backslash at the end)
// stay as they are.
func joinListLines(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inCode, inItem := false, false
	for _, l := range lines {
		if fence.MatchString(l) {
			inCode = !inCode
			inItem = false
			out = append(out, l)
			continue
		}
		if inCode {
			out = append(out, l)
			continue
		}
		prev := ""
		if len(out) > 0 {
			prev = out[len(out)-1]
		}
		hard := strings.HasSuffix(prev, "  ") || strings.HasSuffix(prev, `\`)
		if inItem && !hard && !blockStart.MatchString(l) {
			out[len(out)-1] = prev + " " + strings.TrimSpace(l)
			continue
		}
		inItem = listItem.MatchString(l)
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
