package ui

import (
	"fmt"
	"slices"
	"strings"

	"ferry/internal/fsys"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type pane struct {
	fs         fsys.FS
	cwd        string
	all        []fsys.Entry
	entries    []fsys.Entry // visible, sorted, with ".." first
	cursor     int
	offset     int
	selected   map[string]bool
	showHidden bool
	// sortOf gives the order of a directory and whether it has its own,
	// see sort.go. nil = name A–Z.
	sortOf  func(dir string) (string, bool)
	sortBy  string
	sortRev bool
	sortOwn bool
	loading bool
	anchor  int // start of a Shift selection
	// D, see sizes.go
	sizes       map[string]int64 // directory sizes by absolute path
	sizing      *sizeRun         // running D
	free, total int64            // space of the file system, -1 = not known
	edit        string           // g: the path field, drawn instead of the path
	quota       string           // footer: your quota here, see quota.go
	quotaFull   bool             // 90 % or more of the quota
}

// selectRange marks the entries from a to b (inclusive) and keeps the marks
// outside the range, like Shift+click in Explorer after Ctrl+clicks.
func (p *pane) selectRange(a, b int) {
	if a > b {
		a, b = b, a
	}
	for i := max(a, 0); i <= b && i < len(p.entries); i++ {
		if n := p.entries[i].Name; n != ".." {
			p.selected[n] = true
		}
	}
}

func newPane(f fsys.FS, showHidden bool) *pane {
	return &pane{fs: f, selected: map[string]bool{}, showHidden: showHidden, free: -1, total: -1}
}

func (p *pane) atRoot() bool { return p.fs.Dir(p.cwd) == p.cwd }

func (p *pane) setEntries(all []fsys.Entry, focus string) {
	p.all = all
	p.rebuild(focus)
}

func (p *pane) rebuild(focus string) {
	rest := make([]fsys.Entry, 0, len(p.all))
	for _, e := range p.all {
		if !p.showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		rest = append(rest, e)
	}
	p.sortBy, p.sortRev, p.sortOwn = sortName, false, false
	if p.sortOf != nil {
		spec, own := p.sortOf(p.cwd)
		p.sortBy, p.sortRev = parseSort(spec)
		p.sortOwn = own
	}
	slices.SortStableFunc(rest, func(a, b fsys.Entry) int { return compareEntries(a, b, p.sortBy, p.sortRev, p.dirSize) })
	p.entries = p.entries[:0]
	if !p.atRoot() {
		p.entries = append(p.entries, fsys.Entry{Name: "..", IsDir: true})
	}
	p.entries = append(p.entries, rest...)

	names := make(map[string]bool, len(p.entries))
	for _, e := range p.entries {
		names[e.Name] = true
	}
	for n := range p.selected {
		if !names[n] {
			delete(p.selected, n)
		}
	}
	if focus != "" {
		for i, e := range p.entries {
			if e.Name == focus {
				p.cursor = i
				break
			}
		}
	}
	p.clamp()
}

func (p *pane) clamp() {
	if p.cursor >= len(p.entries) {
		p.cursor = len(p.entries) - 1
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
}

func (p *pane) move(delta int) {
	p.cursor += delta
	p.clamp()
}

func (p *pane) current() (fsys.Entry, bool) {
	if p.cursor < 0 || p.cursor >= len(p.entries) {
		return fsys.Entry{}, false
	}
	return p.entries[p.cursor], true
}

func (p *pane) currentName() string {
	if e, ok := p.current(); ok {
		return e.Name
	}
	return ""
}

// targets returns the selected paths, or the entry under the cursor if
// nothing is selected.
func (p *pane) targets() []string {
	var out []string
	for _, e := range p.entries {
		if p.selected[e.Name] {
			out = append(out, p.fs.Join(p.cwd, e.Name))
		}
	}
	if len(out) == 0 {
		if e, ok := p.current(); ok && e.Name != ".." {
			out = append(out, p.fs.Join(p.cwd, e.Name))
		}
	}
	return out
}

func (p *pane) toggle(name string) {
	if name == ".." || name == "" {
		return
	}
	if p.selected[name] {
		delete(p.selected, name)
	} else {
		p.selected[name] = true
	}
}

func (p *pane) selectionSize() (int, int64) {
	n, size := 0, int64(0)
	for _, e := range p.entries {
		if p.selected[e.Name] {
			n++
			if !e.IsDir {
				size += e.Size
			} else if ds, ok := p.dirSize(e.Name); ok {
				size += ds
			}
		}
	}
	return n, size
}

// render draws the pane. badge is shown at the right of the title line, it
// tells what the sync link of the directory does (see linkBadge).
func (p *pane) render(width, height int, active bool, badge string) string {
	inner := width - 2
	rows := height - 4
	if rows < 1 {
		rows = 1
	}
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+rows {
		p.offset = p.cursor - rows + 1
	}
	if p.offset < 0 {
		p.offset = 0
	}

	title := p.fs.Label() + "  " + p.cwd
	if p.loading {
		title += "  …"
	}
	lines := make([]string, 0, rows+2)
	bw := ansi.StringWidth(badge)
	if limit := inner - 18; bw > limit && limit > 0 { // the path keeps 16 columns, the badge gets shortened
		badge, bw = ansi.Truncate(badge, limit, "…"), limit
	}
	if p.edit != "" {
		label := p.fs.Label() + "  "
		lines = append(lines, titleStyle.Render(label)+padRight(p.edit, inner-ansi.StringWidth(label)))
	} else if bw > 0 && inner-bw-2 >= 8 { // too narrow: only the path
		left := inner - bw - 2
		lines = append(lines, titleStyle.Render(padRight(truncLeft(title, left), left+2))+badge)
	} else {
		lines = append(lines, titleStyle.Render(padRight(truncLeft(title, inner), inner)))
	}

	const sizeW, timeW = 9, 16
	sizing := p.sizing != nil && p.sizing.dir == p.cwd
	showTime := inner >= 56
	nameW := inner - 2 - 1 - sizeW
	if showTime {
		nameW -= timeW + 1
	}
	if nameW < 4 {
		nameW = 4
	}

	for r := 0; r < rows; r++ {
		idx := p.offset + r
		if idx >= len(p.entries) {
			lines = append(lines, strings.Repeat(" ", inner))
			continue
		}
		e := p.entries[idx]
		sel := p.selected[e.Name]
		mark := "  "
		if sel {
			mark = "● "
		}
		name := e.Name
		if e.IsDir && e.Name != ".." {
			name += "/"
		}
		size := ""
		switch {
		case e.Name == "..":
		case e.IsDir:
			size = "<DIR>"
			if ds, ok := p.dirSize(e.Name); ok {
				size = humanSize(ds)
			} else if sizing && !e.IsLink {
				size = "…"
			}
		default:
			size = humanSize(e.Size)
		}
		row := mark + padRight(ansi.Truncate(name, nameW, "…"), nameW) + " " + padLeft(size, sizeW)
		if showTime {
			t := ""
			if !e.ModTime.IsZero() {
				t = e.ModTime.Local().Format("2006-01-02 15:04")
			}
			row += " " + padRight(t, timeW)
		}
		row = padRight(row, inner)

		st := plainStyle
		switch {
		case sel:
			st = selStyle
		case e.IsLink:
			st = linkStyle
		case e.IsDir:
			st = dirStyle
		}
		if idx == p.cursor {
			if active {
				st = st.Background(cursorBgActive)
			} else {
				st = st.Background(cursorBgInactive)
			}
		}
		lines = append(lines, st.Render(row))
	}

	count := len(p.entries)
	if !p.atRoot() {
		count-- // ".."
	}
	footer := fmt.Sprintf("%d entries", count)
	if n, ok := p.sizes[p.cwd]; ok {
		footer += " · " + humanSize(n)
	} else if sizing {
		footer += " · sizes …"
	}
	if n, size := p.selectionSize(); n > 0 {
		footer += fmt.Sprintf(" · %d selected (%s)", n, humanSize(size))
	}
	if p.sortOwn {
		footer += " · " + sortLabel(p.sortBy, p.sortRev) + " (this directory)"
	} else if p.sortBy != sortName || p.sortRev {
		footer += " · " + sortLabel(p.sortBy, p.sortRev)
	}
	if !p.showHidden {
		footer += " · hidden off"
	}
	right := ""
	switch {
	case p.quota != "":
		right = p.quota
	case p.total > 0:
		right = humanSize(p.free) + " free"
	}
	rightStyle := dimStyle
	if p.quota != "" && p.quotaFull {
		rightStyle = errStyle
	}
	if w := ansi.StringWidth(right); right != "" && inner-w-2 >= 20 { // when it gets narrow, the free space is left out first
		lines = append(lines, dimStyle.Render(padRight(ansi.Truncate(footer, inner-w-2, "…"), inner-w))+rightStyle.Render(right))
	} else {
		lines = append(lines, dimStyle.Render(padRight(ansi.Truncate(footer, inner, "…"), inner)))
	}

	border := borderInactive
	if active {
		border = borderActive
	}
	return border.Render(lipgloss.JoinVertical(lipgloss.Left, lines...))
}
