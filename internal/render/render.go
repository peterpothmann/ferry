// Package render turns file content into terminal lines for the viewer:
// syntax highlighting via chroma, CSV/TSV as aligned table, pretty JSON,
// hex dump for binary data.
package render

import (
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"path"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Document is rendered file content.
type Document struct {
	Kind  string   // "Text (Go)", "CSV table", ...
	Notes []string // e.g. "CRLF line endings"
	Lines []string // with ANSI colours
	Plain []string // same lines without ANSI, for search
}

const maxCellWidth = 40

// Render picks a representation based on the file name and content.
func Render(name string, data []byte, style string, partial bool) Document {
	var d Document
	probe := data
	if len(probe) > 8000 {
		probe = probe[:8000]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		const max = 64 << 10
		shown := data
		if len(shown) > max {
			shown = shown[:max]
			d.Notes = append(d.Notes, "hex view of the first 64 KB")
		}
		d.Kind = "binary file"
		d.Lines = strings.Split(strings.TrimRight(hex.Dump(shown), "\n"), "\n")
		d.Plain = d.Lines
		return d
	}

	text := string(data)
	if strings.Contains(text, "\r\n") {
		d.Notes = append(d.Notes, "CRLF (Windows line endings)")
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	text = strings.TrimSuffix(text, "\n")

	switch strings.ToLower(path.Ext(name)) {
	case ".csv":
		if lines, ok := table(text, detectSep(text), partial); ok {
			d.Kind = "CSV table"
			d.Lines = lines
			d.Plain = stripAll(lines)
			return d
		}
	case ".tsv", ".tab":
		if lines, ok := table(text, '\t', partial); ok {
			d.Kind = "TSV table"
			d.Lines = lines
			d.Plain = stripAll(lines)
			return d
		}
	case ".json", ".geojson":
		if !partial {
			var buf bytes.Buffer
			if json.Indent(&buf, []byte(text), "", "  ") == nil {
				text = buf.String()
			}
		}
	}

	text = expandTabs(text, 4)
	lexer := lexers.Match(name)
	if lexer == nil {
		lexer = lexers.Analyse(text)
	}
	if lexer == nil {
		lexer = lexers.Fallback
	}
	d.Kind = lexer.Config().Name
	if lexer == lexers.Fallback || d.Kind == "plaintext" {
		d.Kind = "text"
	}
	d.Lines = highlight(chroma.Coalesce(lexer), text, style)
	d.Plain = strings.Split(text, "\n")
	if len(d.Plain) != len(d.Lines) { // should not happen, keep search usable
		d.Plain = stripAll(d.Lines)
	}
	return d
}

// Appendable reports whether lines added to the end of a file can be rendered
// on their own and appended to a document of this kind. Tables and pretty
// JSON depend on the whole content, a hex dump on byte offsets.
func Appendable(kind, name string) bool {
	switch kind {
	case "binary file", "CSV table", "TSV table", "Markdown":
		return false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".json", ".geojson":
		return false
	}
	return true
}

// Continue renders text that was appended to a document of the given kind,
// e.g. the new lines of a growing log file. text holds whole lines without
// the final line break.
func Continue(kind, text, style string) (lines, plain []string) {
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\r") // a line cut between \r and \n
	text = expandTabs(text, 4)
	plain = strings.Split(text, "\n")
	lexer := lexers.Get(kind)
	if kind == "text" || lexer == nil {
		return plain, plain
	}
	lines = highlight(chroma.Coalesce(lexer), text, style)
	if len(lines) != len(plain) {
		return plain, plain
	}
	return lines, plain
}

// highlight formats each line on its own so colours never bleed across lines.
func highlight(lexer chroma.Lexer, text, styleName string) []string {
	plain := strings.Split(text, "\n")
	it, err := lexer.Tokenise(nil, text)
	if err != nil {
		return plain
	}
	style := styles.Get(styleName)
	formatter := formatters.Get("terminal16m")
	lines := chroma.SplitTokensIntoLines(it.Tokens())
	out := make([]string, 0, len(lines))
	var buf bytes.Buffer
	for _, toks := range lines {
		trimmed := make([]chroma.Token, 0, len(toks))
		for _, t := range toks {
			t.Value = strings.TrimSuffix(t.Value, "\n")
			if t.Value != "" {
				trimmed = append(trimmed, t)
			}
		}
		buf.Reset()
		if err := formatter.Format(&buf, style, chroma.Literator(trimmed...)); err != nil {
			return plain
		}
		out = append(out, strings.TrimRight(buf.String(), "\n"))
	}
	// SplitTokensIntoLines drops a trailing empty line, keep counts aligned.
	for len(out) < len(plain) {
		out = append(out, "")
	}
	return out
}

// detectSep chooses ';' for German-style CSV, ',' otherwise.
func detectSep(text string) rune {
	first := text
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		first = text[:i]
	}
	if strings.Count(first, ";") > strings.Count(first, ",") {
		return ';'
	}
	if strings.Count(first, "\t") > strings.Count(first, ",") {
		return '\t'
	}
	return ','
}

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	ruleStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

func table(text string, sep rune, partial bool) ([]string, bool) {
	if partial { // a cut-off last line would break quoting
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			text = text[:i]
		}
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = sep
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	recs, err := r.ReadAll()
	if err != nil || len(recs) == 0 {
		return nil, false
	}
	var widths []int
	for _, rec := range recs {
		for i, cell := range rec {
			w := ansi.StringWidth(cell)
			if w > maxCellWidth {
				w = maxCellWidth
			}
			if i >= len(widths) {
				widths = append(widths, w)
			} else if w > widths[i] {
				widths[i] = w
			}
		}
	}
	bar := ruleStyle.Render(" │ ")
	row := func(rec []string, st *lipgloss.Style) string {
		cells := make([]string, len(widths))
		for i := range widths {
			c := ""
			if i < len(rec) {
				c = strings.ReplaceAll(rec[i], "\n", "⏎")
			}
			c = ansi.Truncate(c, widths[i], "…")
			c += strings.Repeat(" ", widths[i]-ansi.StringWidth(c))
			if st != nil {
				c = st.Render(c)
			}
			cells[i] = c
		}
		return strings.Join(cells, bar)
	}
	out := make([]string, 0, len(recs)+1)
	out = append(out, row(recs[0], &headerStyle))
	rule := make([]string, len(widths))
	for i, w := range widths {
		rule[i] = strings.Repeat("─", w)
	}
	out = append(out, ruleStyle.Render(strings.Join(rule, "─┼─")))
	for _, rec := range recs[1:] {
		out = append(out, row(rec, nil))
	}
	return out, true
}

func expandTabs(s string, width int) string {
	if !strings.Contains(s, "\t") {
		return s
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		switch r {
		case '\t':
			n := width - col%width
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case '\n':
			b.WriteRune(r)
			col = 0
		default:
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

func stripAll(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.Strip(l)
	}
	return out
}
