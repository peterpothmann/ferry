package ui

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Ctrl+d shows the trash on the server: every delete in every trash directory
// ferry knows, newest first, also after a restart. Space marks an entry, a
// marks the whole delete, r brings the marked entries back to where they
// were, d deletes them permanently. A place that is taken again is asked
// about: next to it as "name (2)", or skip.

type trashEntry struct {
	dir   string // the directory of the delete, root/<time>
	name  string // name in dir
	orig  string // original path from the info file, "" if unknown
	at    time.Time
	isDir bool
	size  int64
}

func (e trashEntry) path() string { return path.Join(e.dir, e.name) }

type trashView struct {
	pane    int
	entries []trashEntry
	marked  map[int]bool
	cursor  int
	offset  int
	loading bool
	err     error
}

type (
	trashListMsg struct {
		entries []trashEntry
		err     error
	}
	// trashRestoredMsg reports a restore. taken lists the entries whose place
	// is taken, they wait for the question.
	trashRestoredMsg struct {
		back  int
		taken []trashEntry
		err   error
	}
)

// remotePane is the pane on the server, -1 in the local mode.
func (m *Model) remotePane() int {
	for i, p := range m.panes {
		if p.fs.IsRemote() {
			return i
		}
	}
	return -1
}

func (m *Model) openTrashView() tea.Cmd {
	i := m.remotePane()
	if i < 0 {
		m.setStatus("the trash view is for the server, local entries are in the recycle bin of Windows")
		return nil
	}
	m.trashv = &trashView{pane: i, marked: map[int]bool{}, loading: true}
	m.mode = modeTrash
	return m.listTrash()
}

// knownTrashRoots lists the trash directories used before and the one from
// trash_dirs. ~/.ferry-trash comes on top, it needs a call to the server.
func (m *Model) knownTrashRoots() []string {
	roots := m.trashRoots()
	if d := m.cfg.TrashDirs[m.host]; d != "" {
		roots = append(roots, d)
	}
	return roots
}

// withHomeTrash adds ~/.ferry-trash. It asks the server, so it runs in a
// command, not in Update.
func withHomeTrash(f fsys.FS, roots []string) []string {
	roots = slices.Clone(roots)
	if home, err := f.Home(); err == nil {
		roots = append(roots, f.Join(home, trashName))
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

func (m *Model) listTrash() tea.Cmd {
	f := m.panes[m.trashv.pane].fs
	known := m.knownTrashRoots()
	return func() tea.Msg {
		roots := withHomeTrash(f, known)
		var out []trashEntry
		for _, root := range roots {
			dirs, err := f.ReadDir(root)
			if err != nil {
				continue
			}
			for _, d := range dirs {
				at, err := time.ParseInLocation(trashStamp, d.Name, time.Local)
				if err != nil || !d.IsDir {
					continue
				}
				dir := f.Join(root, d.Name)
				es, err := f.ReadDir(dir)
				if err != nil {
					continue
				}
				orig := readTrashInfo(f, dir)
				for _, e := range es {
					if e.Name == trashInfo {
						continue
					}
					out = append(out, trashEntry{dir: dir, name: e.Name, orig: orig[e.Name], at: at, isDir: e.IsDir, size: e.Size})
				}
			}
		}
		slices.SortStableFunc(out, func(a, b trashEntry) int {
			if c := b.at.Compare(a.at); c != 0 {
				return c
			}
			return strings.Compare(a.name, b.name)
		})
		return trashListMsg{entries: out}
	}
}

// readTrashInfo maps names in a delete directory to their original paths.
func readTrashInfo(f fsys.FS, dir string) map[string]string {
	out := map[string]string{}
	r, err := f.Open(f.Join(dir, trashInfo))
	if err != nil {
		return out
	}
	b, _ := io.ReadAll(r)
	r.Close()
	for _, l := range strings.Split(string(b), "\n") {
		if name, orig, ok := strings.Cut(l, "\t"); ok {
			out[name] = orig
		}
	}
	return out
}

func (m *Model) onTrashList(msg trashListMsg) {
	v := m.trashv
	if v == nil {
		return
	}
	v.loading, v.entries, v.err = false, msg.entries, msg.err
	v.marked = map[int]bool{}
	v.cursor = min(v.cursor, max(len(v.entries)-1, 0))
}

// chosen returns the marked entries, or the one under the cursor.
func (v *trashView) chosen() []trashEntry {
	var out []trashEntry
	for i, e := range v.entries {
		if v.marked[i] {
			out = append(out, e)
		}
	}
	if len(out) == 0 && v.cursor < len(v.entries) {
		out = append(out, v.entries[v.cursor])
	}
	return out
}

func (m *Model) trashKey(k tea.KeyMsg) tea.Cmd {
	v := m.trashv
	rows := m.searchRows()
	switch k.String() {
	case "esc", "ctrl+d":
		m.trashv = nil
		m.mode = modeNormal
		return nil
	case "up", "k":
		v.cursor--
	case "down", "j":
		v.cursor++
	case "pgup":
		v.cursor -= rows
	case "pgdown":
		v.cursor += rows
	case "home":
		v.cursor = 0
	case "end":
		v.cursor = len(v.entries) - 1
	case " ", "insert":
		if v.cursor < len(v.entries) {
			v.marked[v.cursor] = !v.marked[v.cursor]
			if !v.marked[v.cursor] {
				delete(v.marked, v.cursor)
			}
			v.cursor++
		}
	case "a": // the whole delete of the cursor entry
		if v.cursor < len(v.entries) {
			dir := v.entries[v.cursor].dir
			all := true
			for i, e := range v.entries {
				if e.dir == dir && !v.marked[i] {
					all = false
				}
			}
			for i, e := range v.entries {
				if e.dir == dir {
					if all {
						delete(v.marked, i)
					} else {
						v.marked[i] = true
					}
				}
			}
		}
	case "enter":
		if es := v.chosen(); len(es) > 0 {
			return m.restoreTrash(es, "")
		}
	case "d", "delete":
		if es := v.chosen(); len(es) > 0 {
			m.openConfirm(fmt.Sprintf("Delete %d entry(s) in the trash permanently?", len(es)), func(m *Model) tea.Cmd {
				return m.purgeTrash(es)
			})
		}
		return nil
	case "ctrl+r":
		v.loading = true
		return m.listTrash()
	}
	v.cursor = min(max(v.cursor, 0), max(len(v.entries)-1, 0))
	return nil
}

// restoreTrash moves es back. taken says what to do with a place that is
// taken: "" = report it, "next" = next to it as "name (2)", "skip".
func (m *Model) restoreTrash(es []trashEntry, taken string) tea.Cmd {
	f := m.panes[m.trashv.pane].fs
	m.lastTrash = nil // Ctrl+z would look for entries that may be gone now
	return func() tea.Msg {
		var res trashRestoredMsg
		dirs := map[string]bool{}
		for _, e := range es {
			if e.orig == "" {
				if res.err == nil {
					res.err = fmt.Errorf("%s: the original place is unknown, copy it out by hand", e.name)
				}
				continue
			}
			target := e.orig
			if _, err := f.Lstat(target); err == nil {
				switch taken {
				case "":
					res.taken = append(res.taken, e)
					continue
				case "skip":
					continue
				default:
					target = freeName(f, f.Dir(e.orig), f.Base(e.orig))
				}
			}
			f.MkdirAll(f.Dir(target))
			if err := fsys.RenameNoReplace(f, e.path(), target); err != nil {
				if errors.Is(err, fs.ErrExist) && taken == "" { // taken just now
					res.taken = append(res.taken, e)
					continue
				}
				if res.err == nil {
					res.err = fmt.Errorf("%s: %w", e.name, err)
				}
				continue
			}
			res.back++
			dirs[e.dir] = true
		}
		dropEmptyTrashDirs(f, dirs)
		return res
	}
}

// dropEmptyTrashDirs removes delete directories that hold only the info
// file now.
func dropEmptyTrashDirs(f fsys.FS, dirs map[string]bool) {
	for d := range dirs {
		if es, err := f.ReadDir(d); err == nil && (len(es) == 0 || len(es) == 1 && es[0].Name == trashInfo) {
			f.Remove(f.Join(d, trashInfo))
			f.Remove(d)
		}
	}
}

func (m *Model) onTrashRestored(msg trashRestoredMsg) tea.Cmd {
	text := fmt.Sprintf("%d entry(s) brought back", msg.back)
	if msg.err != nil {
		m.setErr(fmt.Errorf("%s, then: %w", text, msg.err))
	} else {
		m.setStatus(text)
	}
	cmds := []tea.Cmd{m.reload(0), m.reload(1)}
	if m.trashv != nil {
		m.trashv.loading = true
		cmds = append(cmds, m.listTrash())
	}
	if len(msg.taken) > 0 {
		names := make([]string, len(msg.taken))
		for i, e := range msg.taken {
			names[i] = e.name
		}
		taken := msg.taken
		m.openMenu(fmt.Sprintf("%d place(s) are taken again: %s", len(taken), preview(names, 4)), []menuItem{
			{key: "n", label: "Put them next to it as \"name (2)\"", run: func(m *Model) tea.Cmd { return m.restoreTrash(taken, "next") }},
			{key: "s", label: "Skip them, they stay in the trash", run: func(m *Model) tea.Cmd { return nil }},
		}, 1)
		m.menu.ret = modeTrash
	}
	return tea.Batch(cmds...)
}

func (m *Model) purgeTrash(es []trashEntry) tea.Cmd {
	i := m.trashv.pane
	f, r := m.panes[i].fs, m.runners[i]
	return func() tea.Msg {
		dirs := map[string]bool{}
		n := 0
		var firstErr error
		for _, e := range es {
			if err := removeTree(f, r, e.dir, e.name); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			n++
			dirs[e.dir] = true
		}
		dropEmptyTrashDirs(f, dirs)
		if firstErr != nil {
			return trashPurgedMsg{n: n, err: firstErr}
		}
		return trashPurgedMsg{n: n}
	}
}

type trashPurgedMsg struct {
	n   int
	err error
}

func (m *Model) onTrashPurged(msg trashPurgedMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(fmt.Errorf("%d deleted permanently, then: %w", msg.n, msg.err))
	} else {
		m.setStatus(fmt.Sprintf("%d entry(s) deleted permanently", msg.n))
	}
	if m.trashv == nil {
		return nil
	}
	m.trashv.loading = true
	return m.listTrash()
}

func (m *Model) trashViewDraw(inner int) string {
	v := m.trashv
	var b strings.Builder
	title := "Trash on " + m.panes[v.pane].fs.Label()
	b.WriteString(titleStyle.Render(title))
	rows := m.searchRows()
	switch {
	case v.loading && len(v.entries) == 0:
		b.WriteString("\n" + dimStyle.Render("reading the trash …"))
		b.WriteString("\n" + hints(inner, "Esc", "close"))
		return b.String()
	case len(v.entries) == 0:
		b.WriteString("\n" + dimStyle.Render("the trash is empty"))
		b.WriteString("\n" + hints(inner, "Esc", "close"))
		return b.String()
	}
	if v.cursor < v.offset {
		v.offset = v.cursor
	}
	if v.cursor >= v.offset+rows {
		v.offset = v.cursor - rows + 1
	}
	const timeW, sizeW = 16, 9
	nameW := max((inner-2-timeW-1-sizeW-2)/3, 10)
	origW := max(inner-2-timeW-1-nameW-1-sizeW-1, 10)
	for r := 0; r < rows; r++ {
		idx := v.offset + r
		if idx >= len(v.entries) {
			b.WriteString("\n")
			continue
		}
		e := v.entries[idx]
		mark := "  "
		if v.marked[idx] {
			mark = "● "
		}
		name, size := e.name, humanSize(e.size)
		if e.isDir {
			name, size = name+"/", "<DIR>"
		}
		orig := "← " + e.orig
		if e.orig == "" {
			orig = "← (unknown)"
		}
		row := mark + e.at.Format("2006-01-02 15:04") + " " + padRight(ansi.Truncate(name, nameW, "…"), nameW) + " " +
			padLeft(size, sizeW) + " " + truncLeft(orig, origW)
		st := plainStyle
		switch {
		case v.marked[idx]:
			st = selStyle
		case e.isDir:
			st = dirStyle
		}
		if idx == v.cursor {
			st = st.Background(cursorBgActive)
		}
		b.WriteString("\n" + st.Render(padRight(row, inner)))
	}
	count := fmt.Sprintf("%d entries", len(v.entries))
	if n := len(v.marked); n > 0 {
		count += fmt.Sprintf(", %d marked", n)
	}
	b.WriteString("\n" + dimStyle.Render(count) + "  " +
		hints(inner-ansi.StringWidth(count)-2, "Space", "mark", "a", "whole delete", "Enter", "bring back", "d", "delete permanently", "Esc", "close"))
	return b.String()
}
