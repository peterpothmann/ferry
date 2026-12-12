package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"strings"

	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// g edits the path in the title line of the pane. While you type, the pane
// shows the directory of the typed path and the cursor goes to the first
// name that starts with its last part (case does not matter, then names that
// contain it). ↑↓ choose another entry, Tab takes the name under the cursor,
// Enter goes there (for a file: its directory, the cursor on the file), Esc
// goes back to where the pane was. Ctrl+c copies the typed path, Ctrl+o
// opens it in Windows Explorer (only on this computer).
//
// A path pasted into the file panes (Ctrl+v, right click) opens the field
// with the pasted path, on the side the path belongs to.

type pathField struct {
	pane    int
	seq     int    // counts the listings asked for, only the last one counts
	want    string // directory asked for last
	prefix  string // last part of the typed path
	miss    error  // the typed directory cannot be listed
	noMatch bool   // no name in the directory starts with or contains prefix
	saved   paneState
}

// paneState is what Esc gives back to the pane.
type paneState struct {
	cwd                    string
	all                    []fsys.Entry
	selected               map[string]bool
	cursor, offset, anchor int
}

type (
	pathListMsg struct {
		seq     int
		dir     string
		entries []fsys.Entry
		err     error
	}
	pathGoMsg struct {
		seq   int
		path  string
		isDir bool
		err   error
	}
	pathExploreMsg struct{ err error }
)

// openPathField starts editing the path of pane i. value "" = the directory
// of the pane with a separator at the end, so typing adds a name.
func (m *Model) openPathField(i int, value string) tea.Cmd {
	p := m.panes[i]
	if value == "" {
		value = p.cwd
		if !strings.HasSuffix(value, "/") && !strings.HasSuffix(value, `\`) {
			value += pathSep(p.fs, "")
		}
	}
	m.active = i
	m.path = &pathField{pane: i, want: p.cwd, saved: paneState{
		cwd: p.cwd, all: p.all, selected: maps.Clone(p.selected),
		cursor: p.cursor, offset: p.offset, anchor: p.anchor,
	}}
	m.mode = modePath
	m.input.Prompt = ""
	m.input.SetValue(value)
	m.input.CursorEnd()
	return tea.Batch(m.input.Focus(), m.pathPreview())
}

func (m *Model) closePathField() {
	m.mode = modeNormal
	m.path = nil
	m.input.Blur()
	m.input.Prompt = "> "
	m.input.Width = m.width - 10
}

// pathSep is the separator to add after a directory: the last one typed,
// otherwise the one of the side.
func pathSep(f fsys.FS, typed string) string {
	if i := strings.LastIndexAny(typed, `/\`); i >= 0 {
		return typed[i : i+1]
	}
	if f.IsWindows() {
		return `\`
	}
	return "/"
}

// pathSplit returns the directory the typed path names and its last part,
// the start of a name in that directory. "/work/ev" gives "/work" and "ev",
// "/work/" gives "/work" and "".
func (m *Model) pathSplit(text string) (dir, prefix string) {
	f := m.path
	p := m.panes[f.pane]
	t := strings.Trim(strings.TrimSpace(text), `"'`)
	if t == "" {
		return f.saved.cwd, ""
	}
	full := m.expand(f.pane, t)
	base := p.fs.Base(full)
	switch {
	case strings.HasSuffix(t, "/") || strings.HasSuffix(t, `\`), t == "~", base == ".", base == "..",
		p.fs.IsWindows() && len(t) == 2 && t[1] == ':':
		return p.fs.Clean(full), ""
	}
	return p.fs.Dir(full), base
}

// pathPreview lists the directory of the typed path, or only moves the
// cursor when the pane shows that directory already.
func (m *Model) pathPreview() tea.Cmd {
	f := m.path
	p := m.panes[f.pane]
	dir, prefix := m.pathSplit(m.input.Value())
	f.prefix = prefix
	if dir == p.cwd {
		if f.want != dir { // a listing on its way is not wanted any more
			f.seq++
			f.want = dir
		}
		p.loading, f.miss = false, nil
		m.pathMatch()
		return nil
	}
	if dir == f.want {
		return nil // on its way
	}
	f.seq++
	f.want = dir
	p.loading = true
	seq, pfs := f.seq, p.fs
	return func() tea.Msg {
		es, err := pfs.ReadDir(dir)
		if err != nil && len(es) > 0 {
			err = nil
		}
		return pathListMsg{seq: seq, dir: dir, entries: es, err: err}
	}
}

func (m *Model) onPathList(msg pathListMsg) tea.Cmd {
	f := m.path
	if f == nil || m.mode != modePath || msg.seq != f.seq {
		return nil
	}
	p := m.panes[f.pane]
	p.loading = false
	if msg.err != nil {
		f.miss = msg.err
		return nil
	}
	f.miss = nil
	p.cwd = msg.dir
	p.selected = map[string]bool{}
	if msg.dir == f.saved.cwd { // back where the pane was: its marks too
		p.selected = maps.Clone(f.saved.selected)
	}
	p.cursor, p.offset, p.anchor = 0, 0, 0
	p.setEntries(msg.entries, "")
	m.pathMatch()
	return m.fetchSpace(f.pane)
}

// pathMatch puts the cursor on the first name that matches the last part of
// the typed path.
func (m *Model) pathMatch() {
	f := m.path
	p := m.panes[f.pane]
	f.noMatch = false
	if f.prefix == "" {
		switch {
		case p.cwd == f.saved.cwd:
			p.cursor, p.offset = f.saved.cursor, f.saved.offset
		case len(p.entries) > 1 && p.entries[0].Name == "..":
			p.cursor = 1 // the first name, not ".."
		default:
			p.cursor = 0
		}
		p.clamp()
		return
	}
	ms := matchNames(p.entries, f.prefix)
	if f.noMatch = len(ms) == 0; !f.noMatch {
		p.cursor = ms[0]
	}
}

func (m *Model) pathKey(k tea.KeyMsg) tea.Cmd {
	f := m.path
	p := m.panes[f.pane]
	switch k.String() {
	case "esc":
		s := f.saved
		p.loading = false
		if p.cwd != s.cwd {
			p.cwd = s.cwd
			p.setEntries(s.all, "")
		}
		p.selected = s.selected
		p.cursor, p.offset, p.anchor = s.cursor, s.offset, s.anchor
		p.clamp()
		m.closePathField()
		return m.fetchSpace(f.pane)
	case "enter":
		return m.pathGo()
	case "tab":
		return m.pathTake()
	case "up":
		p.move(-1)
		return nil
	case "down":
		p.move(1)
		return nil
	case "pgup":
		p.move(-m.listRows())
		return nil
	case "pgdown":
		p.move(m.listRows())
		return nil
	case "ctrl+c":
		path := m.pathFull()
		m.copyText(path)
		m.setStatus("copied " + path)
		return nil
	case "ctrl+o":
		return m.pathExplore()
	}
	if k.Paste { // a path copied with its line break
		k.Runes = []rune(strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(string(k.Runes))))
	}
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	if m.input.Value() == before {
		return cmd
	}
	return tea.Batch(cmd, m.pathPreview())
}

// pathFull is the typed path, resolved: "~", relative paths, quotes.
func (m *Model) pathFull() string {
	f := m.path
	p := m.panes[f.pane]
	t := strings.TrimSpace(m.input.Value())
	if t == "" {
		return p.cwd
	}
	return p.fs.Clean(m.expand(f.pane, t))
}

// pathTake replaces the last part of the typed path with the name under the
// cursor, a directory gets a separator, so the pane goes into it.
func (m *Model) pathTake() tea.Cmd {
	f := m.path
	p := m.panes[f.pane]
	t := m.input.Value()
	dir, _ := m.pathSplit(t)
	e, ok := p.current()
	if !ok || dir != p.cwd {
		return nil // the listing of the typed directory is not there yet
	}
	head := ""
	if i := strings.LastIndexAny(t, `/\`); i >= 0 {
		head = t[:i+1]
	} else if strings.TrimSpace(t) == "~" {
		head = "~" + pathSep(p.fs, "")
	}
	v := head + e.Name
	if e.IsDir {
		v += pathSep(p.fs, t)
	}
	m.input.SetValue(v)
	m.input.CursorEnd()
	return m.pathPreview()
}

// pathGo goes to the typed path: a directory opens, for a file its
// directory with the cursor on the file. A path that does not exist keeps
// the field open.
func (m *Model) pathGo() tea.Cmd {
	f := m.path
	f.seq++
	seq, pfs, path := f.seq, m.panes[f.pane].fs, m.pathFull()
	return func() tea.Msg {
		e, err := pfs.Stat(path)
		return pathGoMsg{seq: seq, path: path, isDir: err == nil && e.IsDir, err: err}
	}
}

func (m *Model) onPathGo(msg pathGoMsg) tea.Cmd {
	f := m.path
	if f == nil || m.mode != modePath || msg.seq != f.seq {
		return nil
	}
	if msg.err != nil {
		if errors.Is(msg.err, fs.ErrNotExist) {
			msg.err = fmt.Errorf("%s does not exist", msg.path)
		}
		f.miss = msg.err
		f.want = "" // typing on lists again
		return nil
	}
	i := f.pane
	p := m.panes[i]
	m.closePathField()
	if msg.isDir {
		focus := ""
		if msg.path == f.saved.cwd {
			focus = p.currentName()
		}
		return m.load(i, msg.path, focus)
	}
	return m.load(i, p.fs.Dir(msg.path), p.fs.Base(msg.path))
}

// pathExplore opens the typed path in Windows Explorer, a file selected in
// its directory.
func (m *Model) pathExplore() tea.Cmd {
	f := m.path
	p := m.panes[f.pane]
	if p.fs.IsRemote() {
		m.setErr(errors.New("Explorer only opens paths on this computer, this pane is on the server"))
		return nil
	}
	path, pfs, explore := m.pathFull(), p.fs, m.explore
	return func() tea.Msg {
		e, err := pfs.Stat(path)
		switch {
		case err != nil:
			return pathExploreMsg{err: err}
		case e.IsDir:
			return pathExploreMsg{err: explore(path, "")}
		}
		return pathExploreMsg{err: explore(pfs.Dir(path), pfs.Base(path))}
	}
}

func (m *Model) onPathExplore(msg pathExploreMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(fmt.Errorf("Explorer: %w", msg.err))
	} else {
		m.setStatus("opened in Explorer")
	}
	return nil
}

// pasteSide is the pane a pasted path belongs to: a Windows path goes to the
// local side, a path starting with / to the server, otherwise the active
// pane.
func (m *Model) pasteSide(text string) int {
	i := m.active
	win := len(text) >= 3 && text[1] == ':' && (text[2] == '\\' || text[2] == '/') || strings.HasPrefix(text, `\\`)
	unix := strings.HasPrefix(text, "/")
	here, there := m.panes[i].fs, m.panes[1-i].fs
	switch {
	case win && here.IsRemote() && !there.IsRemote(), unix && !here.IsRemote() && there.IsRemote():
		return 1 - i
	}
	return i
}

// pastedPath returns the pasted text when it can be a path: one line.
func pastedPath(text string) (string, bool) {
	t := strings.Trim(strings.TrimSpace(text), `"'`)
	return t, t != "" && !strings.ContainsAny(t, "\r\n")
}

func (m *Model) pathFieldView(inner int) string {
	f := m.path
	var msg string
	switch {
	case f.miss != nil:
		msg = errStyle.Render(f.miss.Error())
	case f.noMatch:
		msg = errStyle.Render(fmt.Sprintf("no name starts with or contains %q", f.prefix))
	default:
		msg = dimStyle.Render("type a path, the list follows")
	}
	return titleStyle.Render("Go to ") + msg + "\n" +
		hints(inner, "Enter", "go there", "↑↓", "choose", "Tab", "take the name", "Ctrl+c", "copy",
			"Ctrl+o", "Explorer", "Esc", "back")
}
