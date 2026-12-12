package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/shell"
	"ferry/internal/transfer"

	tea "github.com/charmbracelet/bubbletea"
)

// d moves the marked entries to a trash instead of deleting them. Locally
// that is the recycle bin of Windows (network drives have none, there only
// permanent deletion is offered). On the server it is a .ferry-trash
// directory on the same file system as the entry, so nothing is copied: the
// directory from trash_dirs first, then ~/.ferry-trash, then the topmost
// directory above the entry where ferry may create one. Each delete goes
// into a directory named by the time, with ferry-trash-info.txt listing the
// original paths. Ctrl+z brings the last delete on the server back. Trash
// directories older than trash_days are emptied when ferry starts.

const (
	trashName   = ".ferry-trash"
	trashStamp  = "2006-01-02_150405.000"
	trashInfo   = "ferry-trash-info.txt"
	trashSuffix = "%s (%d)%s"
)

type trashItem struct{ orig, trashed string }

// trashBatch is one delete: what went where.
type trashBatch struct {
	pane  int
	fs    fsys.FS
	local bool // in the recycle bin, ferry cannot bring it back
	items []trashItem
}

type trashDoneMsg struct {
	batch *trashBatch
	roots []string // trash directories used, remembered for emptying
	n     int
	err   error
}

// askDelete asks how to delete the marked entries.
func (m *Model) askDelete() tea.Cmd {
	i := m.active
	p := m.panes[i]
	paths := p.targets()
	if len(paths) == 0 {
		return nil
	}
	names := make([]string, len(paths))
	for j, x := range paths {
		names[j] = p.fs.Base(x)
	}
	title := fmt.Sprintf("Delete %d item(s) in %s: %s", len(paths), m.location(i), preview(names, 4))
	permanent := menuItem{key: "p", label: "Delete permanently", run: func(m *Model) tea.Cmd {
		return m.deletePermanently(i, paths)
	}}
	cancel := menuItem{key: "esc", label: "Cancel", run: func(m *Model) tea.Cmd { m.setStatus("cancelled"); return nil }}
	switch {
	case p.fs.IsRemote():
		label := "Move to the server trash (Ctrl+z brings it back"
		if m.cfg.TrashDays > 0 {
			label += fmt.Sprintf(", emptied after %d days", m.cfg.TrashDays)
		}
		m.openMenu(title, []menuItem{
			{key: "y", label: label + ")", run: func(m *Model) tea.Cmd { return m.trashRemote(i, paths) }},
			permanent, cancel}, 2)
	case m.canRecycle(p.cwd):
		m.openMenu(title, []menuItem{
			{key: "y", label: "Move to the recycle bin of Windows", run: func(m *Model) tea.Cmd { return m.trashLocal(i, paths) }},
			permanent, cancel}, 2)
	default:
		m.openMenu(title+" (this drive has no recycle bin)", []menuItem{permanent, cancel}, 1)
	}
	return nil
}

func (m *Model) deletePermanently(i int, paths []string) tea.Cmd {
	f := m.panes[i].fs
	return func() tea.Msg {
		for _, x := range paths {
			if err := transfer.RemoveAll(context.Background(), f, x); err != nil {
				return opDoneMsg{err: err, reload: []int{i}}
			}
		}
		return opDoneMsg{text: fmt.Sprintf("%d item(s) deleted permanently", len(paths)), reload: []int{i}}
	}
}

func (m *Model) trashLocal(i int, paths []string) tea.Cmd {
	recycle := m.recycle
	f := m.panes[i].fs
	return func() tea.Msg {
		err := recycle(paths)
		return trashDoneMsg{batch: &trashBatch{pane: i, fs: f, local: true}, n: len(paths), err: err}
	}
}

func (m *Model) trashRemote(i int, paths []string) tea.Cmd {
	f := m.panes[i].fs
	preferred := m.cfg.TrashDirs[m.host]
	return func() tea.Msg {
		home, _ := f.Home()
		batch := &trashBatch{pane: i, fs: f}
		roots, err := moveToTrash(f, preferred, home, paths, time.Now().Format(trashStamp), batch)
		return trashDoneMsg{batch: batch, roots: roots, n: len(batch.items), err: err}
	}
}

// trashCandidates lists the trash directories to try for p, best first.
func trashCandidates(f fsys.FS, preferred, home, p string) []string {
	var out []string
	add := func(d string) {
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	add(preferred)
	if home != "" {
		add(f.Join(home, trashName))
	}
	// the topmost directories above p first: one trash per file system
	parts := strings.Split(strings.Trim(f.Dir(p), "/"), "/")
	for k := 1; k <= len(parts); k++ {
		if parts[0] == "" {
			break
		}
		add("/" + strings.Join(parts[:k], "/") + "/" + trashName)
	}
	return out
}

// moveToTrash moves paths into a trash directory each and records what went
// where in batch. It returns the trash directories it used.
func moveToTrash(f fsys.FS, preferred, home string, paths []string, stamp string, batch *trashBatch) ([]string, error) {
	var roots []string
	info := map[string][]string{} // batch directory → lines for the info file
	defer func() {
		for dir, lines := range info {
			writeTrashInfo(f, dir, lines)
		}
	}()
	for _, p := range paths {
		moved := false
		for _, root := range trashCandidates(f, preferred, home, p) {
			if strings.HasPrefix(p+"/", root+"/") { // never into itself
				continue
			}
			dir := f.Join(root, stamp)
			if err := f.MkdirAll(dir); err != nil {
				continue
			}
			target := freeName(f, dir, f.Base(p))
			if err := fsys.RenameNoReplace(f, p, target); err != nil {
				f.Remove(dir) // only if it is still empty
				continue
			}
			batch.items = append(batch.items, trashItem{orig: p, trashed: target})
			info[dir] = append(info[dir], f.Base(target)+"\t"+p)
			if !slices.Contains(roots, root) {
				roots = append(roots, root)
			}
			moved = true
			break
		}
		if !moved {
			return roots, fmt.Errorf("%s could not be moved to a trash on the same file system "+
				"(set trash_dirs in the config, or delete it permanently with p)", f.Base(p))
		}
	}
	return roots, nil
}

// freeName returns dir/name, or "name (2).ext" and so on if that exists.
func freeName(f fsys.FS, dir, name string) string {
	target := f.Join(dir, name)
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 2; ; n++ {
		if _, err := f.Lstat(target); err != nil {
			return target
		}
		target = f.Join(dir, fmt.Sprintf(trashSuffix, stem, n, ext))
	}
}

// writeTrashInfo adds lines ("name<TAB>original path") to the info file of
// a trash directory, for restoring by hand.
func writeTrashInfo(f fsys.FS, dir string, lines []string) {
	p := f.Join(dir, trashInfo)
	var old []byte
	if r, err := f.Open(p); err == nil {
		old, _ = io.ReadAll(r)
		r.Close()
	}
	w, err := f.Create(p)
	if err != nil {
		return
	}
	w.Write(old)
	w.Write([]byte(strings.Join(lines, "\n") + "\n"))
	w.Close()
}

func (m *Model) onTrashDone(msg trashDoneMsg) tea.Cmd {
	b := msg.batch
	if len(b.items) > 0 || b.local {
		m.lastTrash = b
	}
	m.rememberTrashRoots(msg.roots)
	m.panes[b.pane].selected = map[string]bool{}
	switch {
	case msg.err != nil && b.local:
		m.setErr(fmt.Errorf("recycle bin: %w", msg.err))
	case msg.err != nil:
		m.setErr(fmt.Errorf("%d item(s) in the trash, then: %w", msg.n, msg.err))
	case b.local:
		m.setStatus(fmt.Sprintf("%d item(s) in the recycle bin of Windows", msg.n))
	default:
		where := ""
		if len(msg.roots) > 0 {
			where = " " + strings.Join(msg.roots, ", ")
		}
		m.setStatus(fmt.Sprintf("%d item(s) moved to the trash%s · Ctrl+z brings them back", msg.n, where))
	}
	return m.load(b.pane, m.panes[b.pane].cwd, "")
}

// undoTrash brings the last delete on the server back. Entries whose place
// is taken again stay in the trash.
func (m *Model) undoTrash() tea.Cmd {
	b := m.lastTrash
	switch {
	case b == nil:
		m.setStatus("nothing to bring back")
		return nil
	case b.local:
		m.setStatus("local items are in the recycle bin of Windows, restore them there")
		return nil
	}
	m.lastTrash = nil
	f := b.fs
	return func() tea.Msg {
		back, taken := 0, 0
		var firstErr error
		dirs := map[string]bool{}
		for _, it := range b.items {
			dirs[f.Dir(it.trashed)] = true
			if _, err := f.Lstat(it.orig); err == nil {
				taken++
				continue
			}
			f.MkdirAll(f.Dir(it.orig))
			if err := fsys.RenameNoReplace(f, it.trashed, it.orig); err != nil {
				if errors.Is(err, fs.ErrExist) { // taken just now
					taken++
					continue
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			back++
		}
		for d := range dirs { // empty now apart from the info file: remove it
			if es, err := f.ReadDir(d); err == nil && len(es) <= 1 {
				f.Remove(f.Join(d, trashInfo))
				f.Remove(d)
			}
		}
		text := fmt.Sprintf("%d item(s) brought back", back)
		if taken > 0 {
			text += fmt.Sprintf(", %d stay in the trash because their place is taken", taken)
		}
		if firstErr != nil {
			return opDoneMsg{err: fmt.Errorf("%s, then: %w", text, firstErr), reload: []int{0, 1}}
		}
		return opDoneMsg{text: text, reload: []int{0, 1}}
	}
}

// trashRootsFile remembers the trash directories used on a host, so that
// they are emptied even if they are not where ferry looks first.
func (m *Model) trashRootsFile() string {
	if m.cfg.FilePath() == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(m.cfg.FilePath()), "trash", m.host+".txt")
}

func (m *Model) trashRoots() []string {
	p := m.trashRootsFile()
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(bytes.TrimSpace(b)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (m *Model) rememberTrashRoots(roots []string) {
	known := m.trashRoots()
	changed := false
	for _, r := range roots {
		if !slices.Contains(known, r) {
			known = append(known, r)
			changed = true
		}
	}
	if p := m.trashRootsFile(); changed && p != "" {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(strings.Join(known, "\n")+"\n"), 0o644)
	}
}

// emptyOldTrash removes the trash directories older than trash_days on the
// server. It runs in the background when ferry starts and says nothing
// unless it removed something.
func (m *Model) emptyOldTrash() tea.Cmd {
	if m.localOnly || m.cfg.TrashDays <= 0 {
		return nil
	}
	i := 1
	f := m.panes[i].fs
	if !f.IsRemote() {
		return nil
	}
	known := m.knownTrashRoots()
	r := m.runners[i]
	limit := time.Now().AddDate(0, 0, -m.cfg.TrashDays)
	return func() tea.Msg {
		roots := withHomeTrash(f, known)
		removed := 0
		for _, root := range roots {
			es, err := f.ReadDir(root)
			if err != nil {
				continue
			}
			for _, e := range es {
				t, err := time.ParseInLocation(trashStamp, e.Name, time.Local)
				if err != nil || !e.IsDir || t.After(limit) {
					continue
				}
				if removeTree(f, r, root, e.Name) == nil {
					removed++
				}
			}
		}
		if removed == 0 {
			return nil
		}
		return opDoneMsg{text: fmt.Sprintf("trash: %d delete(s) older than %d days emptied", removed, m.cfg.TrashDays)}
	}
}

// removeTree removes root/name, with rm -rf on the server if possible,
// which is much faster than one SFTP call per file.
func removeTree(f fsys.FS, r shell.Runner, root, name string) error {
	if r != nil {
		var out bytes.Buffer
		code, err := r.Run(context.Background(), root, "rm -rf -- "+shell.Quote(name), &out)
		if err == nil && code == 0 {
			return nil
		}
	}
	err := transfer.RemoveAll(context.Background(), f, f.Join(root, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
