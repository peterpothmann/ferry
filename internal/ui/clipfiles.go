package ui

import (
	"errors"
	"fmt"
	"strings"

	"ferry/internal/fsys"
	"ferry/internal/transfer"

	tea "github.com/charmbracelet/bubbletea"
)

// File clipboard: Ctrl+c or Ctrl+x remembers the marked entries (or the one
// under the cursor), Ctrl+v pastes them into the current directory of the
// active pane, on either side. Pasting into the directory the entries came
// from creates duplicates ("name copy.txt"). A cut pasted on the same side is
// a rename, so moving a large directory on the server copies nothing.
//
// Windows Terminal binds Ctrl+v to its own paste and sends the clipboard text
// instead of the key. Ctrl+c therefore puts clipMarker on the system
// clipboard, see pasteguard.go. y and Y copy paths as text.

type fileClip struct {
	fs    fsys.FS
	dir   string
	paths []string
	cut   bool
}

func (m *Model) clipFiles(cut bool) tea.Cmd {
	p := m.panes[m.active]
	paths := p.targets()
	if len(paths) == 0 {
		return nil
	}
	m.fclip = &fileClip{fs: p.fs, dir: p.cwd, paths: paths, cut: cut}
	_ = m.clipWrite(string(clipMarker))
	verb := "copied"
	if cut {
		verb = "cut"
	}
	m.setStatus(fmt.Sprintf("%d item(s) %s, Ctrl+v pastes them into the current directory", len(paths), verb))
	return nil
}

// sameFS reports whether a and b are the same file system: both local or
// both the server (ferry connects to one server at a time).
func sameFS(a, b fsys.FS) bool { return a.IsRemote() == b.IsRemote() }

type pasteRenamedMsg struct{ n int }

func (m *Model) pasteFiles() tea.Cmd {
	c := m.fclip
	if c == nil {
		m.setErr(errors.New("nothing to paste, Ctrl+c or Ctrl+x takes files first"))
		return nil
	}
	p := m.panes[m.active]
	dst := p.cwd
	if dst == "" {
		return nil
	}
	same := sameFS(c.fs, p.fs)
	if same {
		for _, s := range c.paths {
			if rel, ok := p.fs.Rel(s, dst); ok && len(rel) > 0 {
				m.setErr(fmt.Errorf("%s cannot go into its own subdirectory", p.fs.Base(s)))
				return nil
			}
		}
	}
	rel, ok := p.fs.Rel(c.dir, dst)
	here := same && ok && len(rel) == 0
	job := transfer.Job{Src: c.fs, Dst: p.fs, Sources: c.paths, DstDir: dst, Move: c.cut}
	from := c.fs.Label() + ":" + c.dir

	switch {
	case here && c.cut:
		m.setErr(errors.New("the cut entries are already in this directory"))
		return nil
	case here: // duplicates next to the originals
		return func() tea.Msg {
			entries, err := p.fs.ReadDir(dst)
			if err != nil {
				return transferDoneMsg{res: transfer.Result{Err: err}}
			}
			used := map[string]bool{}
			for _, e := range entries {
				used[foldName(p.fs, e.Name)] = true
			}
			job.Names = map[string]string{}
			for _, s := range c.paths {
				e, err := c.fs.Stat(s)
				if err != nil {
					return transferDoneMsg{res: transfer.Result{Err: err}}
				}
				n := duplicateName(p.fs, used, c.fs.Base(s), e.IsDir)
				used[foldName(p.fs, n)] = true
				job.Names[s] = n
			}
			return transferPlanMsg{job: job, srcPane: -1, from: from}
		}
	case same && c.cut: // a rename, unless something would be overwritten
		return func() tea.Msg {
			if conflicts := transfer.Conflicts(job); len(conflicts) > 0 {
				return transferPlanMsg{job: job, srcPane: -1, from: from, conflicts: conflicts}
			}
			for i, s := range c.paths {
				if err := p.fs.Rename(s, p.fs.Join(dst, c.fs.Base(s))); err != nil {
					// e.g. C: to D: on Windows: copy and delete the rest instead
					job.Sources = c.paths[i:]
					return transferPlanMsg{job: job, srcPane: -1, from: from}
				}
			}
			return pasteRenamedMsg{n: len(c.paths)}
		}
	}
	return func() tea.Msg {
		return transferPlanMsg{job: job, srcPane: -1, from: from, conflicts: transfer.Conflicts(job)}
	}
}

func (m *Model) onPasteRenamed(msg pasteRenamedMsg) tea.Cmd {
	m.setStatus(fmt.Sprintf("✓ %d item(s) moved", msg.n))
	m.fclip = nil
	return tea.Batch(m.reload(0), m.reload(1))
}

// foldName is the key under which a name counts as taken: case-insensitive
// on Windows.
func foldName(f fsys.FS, name string) string {
	if f.IsWindows() {
		return strings.ToLower(name)
	}
	return name
}

// duplicateName returns a free name for a copy of name: "report copy.txt",
// then "report copy 2.txt". Directories and names without an extension
// (".bashrc", "Makefile") get the suffix at the end.
func duplicateName(f fsys.FS, used map[string]bool, name string, isDir bool) string {
	stem, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); !isDir && i > 0 {
		stem, ext = name[:i], name[i:]
	}
	for i := 1; ; i++ {
		n := stem + " copy" + ext
		if i > 1 {
			n = fmt.Sprintf("%s copy %d%s", stem, i, ext)
		}
		if !used[foldName(f, n)] {
			return n
		}
	}
}
