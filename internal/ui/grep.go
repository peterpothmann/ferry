package ui

import (
	"bufio"
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ferry/internal/fsys"
	"ferry/internal/shell"

	"github.com/charmbracelet/x/ansi"
)

// Content search: Tab in the input of F switches to it. It finds lines that
// contain the text, upper and lower case do not matter, no wildcards. On the
// server one grep call does the work, locally (and over SFTP if grep fails)
// ferry reads the files itself. Binary files, files larger than
// grepMaxBytes and the directories in grepSkipDirs are left out. Each file
// gives at most grepPerFile lines. o opens the file at the line with the
// text marked.

const (
	grepPerFile  = 20
	grepMaxBytes = 32 << 20
	grepLineMax  = 300 // characters of a line that are kept
)

var grepSkipDirs = []string{".git", ".svn", ".hg", "__pycache__", "node_modules", ".ipynb_checkpoints"}

// pendingFind is what o in the content results wants the viewer to show:
// path at line, with text marked.
type pendingFind struct {
	path string
	text string
	line int
}

// grepFiles hands every matching line below root to sink.
func grepFiles(ctx context.Context, f fsys.FS, r shell.Runner, root, text string, sink *searchSink) error {
	if r != nil {
		w := &grepWriter{add: sink.add}
		_, err := r.Run(ctx, root, grepCommand(text), w)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && w.started {
			return nil
		}
		if w.hits > 0 {
			return err
		}
	}
	needle := strings.ToLower(text)
	return walkTree(ctx, f, root, sink, func(dir, rel string, e fsys.Entry) bool {
		if e.IsDir || !e.Mode.IsRegular() || e.Size == 0 || e.Size > grepMaxBytes {
			return true
		}
		return grepFile(ctx, f, f.Join(dir, e.Name), rel, needle, sink)
	}, func(name string) bool { return slices.Contains(grepSkipDirs, name) })
}

// grepCommand runs grep on the server: recursive, case-insensitive, fixed
// text, binary files left out, line numbers, the file name ended by NUL.
func grepCommand(text string) string {
	var b strings.Builder
	b.WriteString("printf '" + searchMarker + "\\0'; grep -rIinF --null --line-buffered -m " + strconv.Itoa(grepPerFile))
	for _, d := range grepSkipDirs {
		b.WriteString(" --exclude-dir=" + shell.Quote(d))
	}
	b.WriteString(" -e " + shell.Quote(text) + " . 2>/dev/null; true")
	return b.String()
}

// grepWriter parses the output of grepCommand while it arrives:
// "./path\0line:text\n" per match.
type grepWriter struct {
	buf     []byte
	started bool
	hits    int
	full    bool
	add     func(searchHit) bool
}

func (w *grepWriter) Write(p []byte) (int, error) {
	if w.full {
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	if !w.started {
		i := bytes.Index(w.buf, []byte(searchMarker+"\x00"))
		if i < 0 {
			return len(p), nil
		}
		w.started = true
		w.buf = w.buf[i+len(searchMarker)+1:]
	}
	for {
		nl := bytes.IndexByte(w.buf, '\n')
		if nl < 0 {
			break
		}
		rec := w.buf[:nl]
		w.buf = w.buf[nl+1:]
		name, rest, ok := bytes.Cut(rec, []byte{0})
		if !ok {
			continue
		}
		num, line, ok := bytes.Cut(rest, []byte{':'})
		n, err := strconv.Atoi(string(num))
		if !ok || err != nil {
			continue
		}
		h := searchHit{rel: strings.TrimPrefix(string(name), "./"), line: n, text: cleanLine(string(line))}
		if !w.add(h) {
			w.full, w.buf = true, nil
			break
		}
		w.hits++
	}
	return len(p), nil
}

// cleanLine shortens a found line and drops what would break the list.
func cleanLine(s string) string {
	s = strings.TrimRight(s, "\r")
	s = strings.ReplaceAll(s, "\t", "  ")
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > grepLineMax {
		s = string([]rune(s)[:grepLineMax]) + "…"
	}
	return s
}

// grepFile reads one file and hands its matching lines to sink. A file
// with a NUL byte in its first 8 KB counts as binary and is left out. It
// returns false when the walk has to stop.
func grepFile(ctx context.Context, f fsys.FS, p, rel, needle string, sink *searchSink) bool {
	rc, err := f.Open(p)
	if err != nil {
		return true
	}
	defer rc.Close()
	br := bufio.NewReaderSize(rc, 64<<10)
	if head, _ := br.Peek(8 << 10); bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	found := 0
	for n := 1; sc.Scan(); n++ {
		if n%1000 == 0 && ctx.Err() != nil {
			return false
		}
		line := sc.Text()
		if !strings.Contains(strings.ToLower(line), needle) {
			continue
		}
		if !sink.add(searchHit{rel: rel, line: n, text: cleanLine(line)}) {
			return false
		}
		if found++; found == grepPerFile {
			break
		}
	}
	return ctx.Err() == nil
}

// contentRow draws one hit of the content search: "path:line  text" with
// the text marked.
func contentRow(h searchHit, pattern string, inner int, cur bool) string {
	where := h.rel + ":" + strconv.Itoa(h.line)
	whereW := min(ansi.StringWidth(where), max(inner*2/5, 12))
	where = padRight(truncLeft(where, whereW), whereW)
	textW := max(inner-2-whereW-2, 4)
	text := ansi.Truncate(h.text, textW, "…")
	if cur {
		row := padRight("  "+where+"  "+text, inner)
		return plainStyle.Background(cursorBgActive).Render(row)
	}
	return padRight("  "+dirStyle.Render(where)+"  "+highlightAll(text, strings.ToLower(pattern), false), inner)
}

// applyFind shows the line and marks the text the content search found in
// v, if o asked for it. It runs when v has loaded.
func (m *Model) applyFind(v *viewer) {
	pf := m.pendingFind
	if pf == nil || v.path != pf.path || v.loading {
		return
	}
	m.pendingFind = nil
	v.setSearch(pf.text)
	// the match nearest to the line: tables and JSON may move lines a little
	best := -1
	for _, l := range v.matches {
		if best < 0 || abs(l-(pf.line-1)) < abs(best-(pf.line-1)) {
			best = l
		}
	}
	if best >= 0 {
		v.match = best
	} else {
		v.match = -1
		v.y, v.sub = pf.line-1, 0
	}
	if v.match >= 0 {
		v.center(m.height)
	} else {
		v.scroll(0, m.height)
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
