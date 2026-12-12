package ui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/render"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type viewer struct {
	fs   fsys.FS
	path string
	name string
	size int64
	tail bool // showing the end of a file larger than the limit
	cut  bool // content is only part of the file

	doc     render.Document
	loading bool
	err     error

	// Markdown files show rendered, m switches to the source and back
	source  bool
	mdWidth int  // columns the rendered text is wrapped at, 0 = render as source
	mdLight bool // colors for a light background

	y, x    int
	sub     int // first shown screen row of line y when lines wrap
	wrapW   int // terminal width long lines wrap at, 0 = no wrapping, see wrap.go
	search  string
	matches []int // line indices that contain search, ascending
	match   int   // current match line, -1 = none

	// marked lines for copying, see copy.go
	sel        bool
	selA, selB int // first marked line and the line the marking moves
	dragging   bool
	dragMoved  bool

	// command output (":"), see run.go
	live   bool     // command still running
	outRaw []string // raw output lines, the last one may be incomplete

	// file tabs, see tabs.go
	tab    bool // one of Model.tabs: Esc keeps it open in the background
	seen   int  // when the tab was shown last, the oldest one goes first
	unseen bool // the file grew while the tab was in the background

	// follow mode, see follow.go
	follow     bool      // keep reading what is written to the file
	appendable bool      // new lines can be appended, otherwise the file is reloaded
	polling    bool      // a check or a reload is running
	lastPoll   time.Time // start of the last check
	gone       error     // the file could not be read at the last check
	newLines   int       // lines added below the view since the user scrolled up
	mtime      time.Time
	off        int64  // file offset after the last complete line shown
	sig        []byte // the bytes before off, to notice a file rewritten in place
	partial    bool   // the last line has no line break yet
	bytes      int64  // bytes shown, kept below viewer_max_bytes
}

type viewLoadedMsg struct {
	v    *viewer // the file viewer it is for, nil for diffs
	path string
	tail bool
	cut  bool
	doc  render.Document
	err  error

	// follow mode, see the viewer fields of the same names
	refresh bool // reload of a followed file: keep the position
	size    int64
	mtime   time.Time
	off     int64
	sig     []byte
	partial bool
	bytes   int64
}

// sigLen is how many bytes before the end of the shown content are compared
// on each check.
const sigLen = 64

// statter is implemented by *os.File and *sftp.File. Its size comes from the
// open handle and is current, the directory listing may be older.
type statter interface{ Stat() (fs.FileInfo, error) }

func loadView(v *viewer, limit int64, tail, refresh bool, style string) tea.Cmd {
	f, p, name, size := v.fs, v.path, v.name, v.size
	mdWidth, mdLight := v.mdWidth, v.mdLight
	if v.source {
		mdWidth = 0
	}
	return func() tea.Msg {
		msg := viewLoadedMsg{v: v, path: p, tail: tail, refresh: refresh}
		r, err := f.Open(p)
		if err != nil {
			msg.err = err
			return msg
		}
		defer r.Close()
		if st, ok := r.(statter); ok {
			if fi, err := st.Stat(); err == nil {
				if fi.Size() > 0 {
					size = fi.Size()
				}
				msg.mtime = fi.ModTime()
			}
		}
		msg.size = size
		cut := size > limit
		var start int64
		if cut && tail {
			start = size - limit
			if _, err := r.Seek(start, io.SeekStart); err != nil {
				msg.err = err
				return msg
			}
		}
		var data []byte
		if size > 0 {
			// One large Read lets the SFTP client fetch chunks concurrently.
			data = make([]byte, min(size-start, limit))
			got, err := io.ReadFull(r, data)
			if err != nil && err != io.ErrUnexpectedEOF {
				msg.err = err
				return msg
			}
			data = data[:got]
		} else { // size unknown (e.g. /proc files)
			data, err = io.ReadAll(io.LimitReader(r, limit))
			if err != nil {
				msg.err = err
				return msg
			}
		}
		nl := bytes.LastIndexByte(data, '\n')
		msg.off = start + int64(nl+1)
		msg.partial = nl < len(data)-1
		msg.sig = slices.Clone(data[max(0, nl+1-sigLen) : nl+1])
		if start > 0 { // drop the partial first line
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			}
		}
		msg.cut, msg.bytes = cut, int64(len(data))
		if mdWidth > 0 && !cut && render.IsMarkdown(name) {
			msg.doc = render.Markdown(name, data, style, mdWidth, mdLight)
		} else {
			msg.doc = render.Render(name, data, style, cut)
		}
		return msg
	}
}

func (v *viewer) bodyHeight(h int) int {
	if h-2 < 1 {
		return 1
	}
	return h - 2
}

func (v *viewer) maxY(h int) int {
	m := len(v.doc.Lines) - v.bodyHeight(h)
	if m < 0 {
		return 0
	}
	return m
}

func (v *viewer) scroll(dy, h int) {
	if v.wrapW > 0 {
		v.moveRows(dy)
		if v.atEnd(h) {
			v.toEnd(h)
		}
		return
	}
	v.sub = 0
	v.y += dy
	if v.y > v.maxY(h) {
		v.y = v.maxY(h)
	}
	if v.y < 0 {
		v.y = 0
	}
}

// setSearch stores the search text and collects every line that contains
// it (case-insensitive). It does not move the view.
func (v *viewer) setSearch(s string) {
	v.search = s
	v.matches = v.matches[:0]
	v.match = -1
	if s == "" {
		return
	}
	needle := strings.ToLower(s)
	for i, p := range v.doc.Plain {
		if strings.Contains(strings.ToLower(p), needle) {
			v.matches = append(v.matches, i)
		}
	}
}

// refreshSearch recomputes matches after the content changed and keeps the
// current match if it still exists.
func (v *viewer) refreshSearch() {
	cur := v.match
	v.setSearch(v.search)
	if _, ok := slices.BinarySearch(v.matches, cur); ok {
		v.match = cur
	}
}

// next moves to the next (dir = +1) or previous (dir = -1) matching line and
// wraps around. Without a current match it starts at the top of the view.
func (v *viewer) next(dir int) bool {
	if len(v.matches) == 0 {
		return false
	}
	cur := v.match
	if cur < 0 {
		cur = v.y - 1
		if dir < 0 {
			cur = v.y + 1
		}
	}
	if dir > 0 {
		i, _ := slices.BinarySearch(v.matches, cur+1)
		if i == len(v.matches) {
			i = 0
		}
		v.match = v.matches[i]
		return true
	}
	i, _ := slices.BinarySearch(v.matches, cur)
	i--
	if i < 0 {
		i = len(v.matches) - 1
	}
	v.match = v.matches[i]
	return true
}

func (v *viewer) isMatch(line int) bool {
	_, ok := slices.BinarySearch(v.matches, line)
	return ok
}

// highlightAll marks every occurrence of needle (lower case) in a plain line.
// The line loses its syntax colours, the matches are easier to see that way.
func highlightAll(plain, needle string, current bool) string {
	lower := strings.ToLower(plain)
	if len(lower) != len(plain) || needle == "" { // case mapping changed byte offsets
		return plain
	}
	st := otherMatchStyle
	if current {
		st = matchStyle
	}
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(lower[i:], needle)
		if j < 0 {
			break
		}
		b.WriteString(plain[i : i+j])
		b.WriteString(st.Render(plain[i+j : i+j+len(needle)]))
		i += j + len(needle)
	}
	b.WriteString(plain[i:])
	return b.String()
}

func (v *viewer) center(h int) {
	v.y, v.sub = v.match, 0
	v.scroll(-v.bodyHeight(h)/3, h)
}

// view draws the viewer. tabs replaces the file name in the title when
// several files are open.
func (v *viewer) view(w, h int, tabs string) string {
	var b strings.Builder
	title := v.name
	if tabs != "" {
		title = ""
	}
	if v.doc.Kind != "" {
		title += "  [" + v.doc.Kind + "]"
	}
	for _, n := range v.doc.Notes {
		title += "  · " + n
	}
	if v.cut {
		if v.tail {
			title += fmt.Sprintf("  · end of file (%s total, Home loads the start)", humanSize(v.size))
		} else {
			title += fmt.Sprintf("  · start of file (%s total, End loads the end)", humanSize(v.size))
		}
	}
	if v.tab {
		switch {
		case v.gone != nil && errors.Is(v.gone, fs.ErrNotExist):
			title += "  · file not found"
		case v.gone != nil:
			title += "  · cannot read: " + v.gone.Error()
		case v.follow:
			title += "  · live"
		default:
			title += "  · paused (F follows)"
		}
	}
	b.WriteString(ansi.Truncate(tabs+titleStyle.Render(strings.TrimLeft(title, " ")), w, "…"))
	b.WriteString("\x1b[0m\n")

	body := v.bodyHeight(h)
	last := v.y // last line in view
	switch {
	case v.loading:
		b.WriteString(dimStyle.Render("loading …"))
		b.WriteString(strings.Repeat("\n", body))
	case v.err != nil:
		b.WriteString(errStyle.Render(v.err.Error()))
		b.WriteString(strings.Repeat("\n", body))
	default:
		needle := strings.ToLower(v.search)
		gw := v.gutter()
		digits := gw - 3
		for _, row := range v.screenRows(body, w-gw) {
			idx := row.idx
			if idx < 0 {
				b.WriteString(dimStyle.Render("~"))
				b.WriteByte('\n')
				continue
			}
			last = idx
			g := fmt.Sprintf("%*d │ ", digits, idx+1)
			if row.k > 0 { // a wrapped line goes on
				g = fmt.Sprintf("%*s │ ", digits, "")
			}
			line := v.doc.Lines[idx]
			switch {
			case v.marked(idx):
				g = editorSel.Render(g)
				line = editorSel.Render(padRight(ansi.Cut(v.doc.Plain[idx], row.a, row.b), w-gw))
				b.WriteString(g + line + "\n")
				continue
			case idx == v.match:
				g = matchStyle.Render(g)
				line = highlightAll(v.doc.Plain[idx], needle, true)
			case v.search != "" && v.isMatch(idx):
				g = otherMatchStyle.Render(g)
				line = highlightAll(v.doc.Plain[idx], needle, false)
			default:
				g = dimStyle.Render(g)
			}
			b.WriteString(g)
			b.WriteString(ansi.Cut(line, row.a, row.b))
			b.WriteString("\x1b[0m\n")
		}
	}

	pos := ""
	if n := len(v.doc.Lines); n > 0 {
		pos = fmt.Sprintf("lines %d–%d of %d", v.y+1, min(last+1, n), n)
		if v.x > 0 && v.wrapW == 0 {
			pos += fmt.Sprintf(" · column %d", v.x+1)
		}
		pos += "   "
	}
	pos = dimStyle.Render(pos)
	if v.newLines > 0 && !v.atEnd(h) {
		pos += selStyle.Render(fmt.Sprintf("+%d new (G)", v.newLines)) + "   "
	}
	if v.search != "" {
		switch {
		case len(v.matches) == 0:
			pos += errStyle.Render(fmt.Sprintf("%q: no match", v.search)) + "   "
		case v.match < 0:
			pos += matchStyle.Render(fmt.Sprintf("%q: %d lines", v.search, len(v.matches))) + "   "
		default:
			i, _ := slices.BinarySearch(v.matches, v.match)
			pos += matchStyle.Render(fmt.Sprintf("%q: %d/%d", v.search, i+1, len(v.matches))) + "   "
		}
	}
	keys := []string{"↑↓", "scroll"}
	if v.tab {
		if tabs != "" {
			keys = append(keys, "←→ Tab 1-9", "other file")
		}
		keys = append(keys, "Esc", "back", "x", "close")
	}
	switch {
	case v.wrapW > 0:
		keys = append(keys, "w", "no wrap")
	case v.tab && tabs != "": // ← → switch files
		keys = append(keys, "Shift+←→", "sideways", "w", "wrap")
	default:
		keys = append(keys, "←→", "sideways", "w", "wrap")
	}
	if v.tab && render.IsMarkdown(v.name) { // early, so a narrow terminal still shows it
		if v.source {
			keys = append(keys, "m", "rendered")
		} else {
			keys = append(keys, "m", "source")
		}
	}
	keys = append(keys, "/ Ctrl+f", "search")
	if len(v.matches) > 0 { // next/previous only mean something after a search
		keys = append(keys, "Ctrl+↓ n", "next", "Ctrl+↑ N", "previous")
	}
	if v.tab {
		keys = append(keys, "F", "follow")
	}
	keys = append(keys, "t", "start/end", "Shift+↑↓", "mark", "y", "copy")
	if v.tab {
		keys = append(keys, "e", "edit")
	}
	if !v.tab {
		keys = append(keys, "Esc", "close")
	}
	b.WriteString(pos + hints(w-ansi.StringWidth(pos), keys...))
	return b.String()
}

// markdownLayout sets the width and colors a Markdown file is rendered
// with: the viewer width without the line numbers.
func (m *Model) markdownLayout(v *viewer) {
	v.mdWidth = max(m.width-8, 20)
	v.mdLight = m.cfg.Theme == "light"
}

// markdownResized renders the shown Markdown file again for a new terminal
// width. Tabs in the background keep their width until they load again.
func (m *Model) markdownResized() tea.Cmd {
	var cmd tea.Cmd
	for _, v := range m.tabs {
		w := v.mdWidth
		m.markdownLayout(v)
		if w == v.mdWidth || !render.IsMarkdown(v.name) {
			continue
		}
		if v == m.viewer && !v.source && !v.loading && !v.polling {
			v.polling = true
			cmd = loadView(v, m.cfg.ViewerMaxBytes, v.tail, true, m.cfg.ViewerStyle)
		}
	}
	return cmd
}
