package ui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/open"
	"ferry/internal/syncer"
	"ferry/internal/transfer"

	tea "github.com/charmbracelet/bubbletea"
)

// "o" opens a text file in the text editor and images, PDF and other
// documents in the application Windows associates with their type. A server
// file is downloaded to a temporary copy first. ferry then watches the copy and uploads every saved version, but
// only if the server file has not changed since it was downloaded. Otherwise
// it asks.

type stamp struct {
	size  int64
	mtime int64
}

func localStamp(p string) (stamp, error) {
	st, err := os.Stat(p)
	if err != nil {
		return stamp{}, err
	}
	return stamp{st.Size(), st.ModTime().UnixNano()}, nil
}

func remoteStamp(f fsys.FS, p string) (stamp, error) {
	e, err := f.Stat(p)
	if err != nil {
		return stamp{}, err
	}
	return stamp{e.Size, e.ModTime.Unix()}, nil
}

type editSession struct {
	id     int
	fs     fsys.FS
	rpath  string // file on the server
	local  string // temporary copy
	name   string
	server stamp // server state the copy is based on

	synced    stamp     // state of the copy that matches the server
	seen      stamp     // last observed state of the copy
	changedAt time.Time // when seen last changed
	skip      stamp     // "decide later": ignore the copy while it has this state
	busy      bool
	conflict  bool
}

type (
	editTickMsg   struct{}
	editorDoneMsg struct{ err error }
	editOpenedMsg struct {
		s   *editSession
		err error
	}
	editUploadedMsg struct {
		id     int
		server stamp
		synced stamp
		note   string
		err    error
	}
	editConflictMsg struct {
		id     int
		reason string
	}
)

// launchProcess starts an editor or viewer. Terminal editors take over the
// screen like the "S" shell, GUI programs run on their own.
func launchProcess(cmd *exec.Cmd, terminal bool) tea.Cmd {
	if terminal {
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return editorDoneMsg{err: err} })
	}
	return func() tea.Msg {
		if err := cmd.Start(); err != nil {
			return editorDoneMsg{err: err}
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
}

func (m *Model) editAt(id int) *editSession {
	for _, s := range m.edits {
		if s.id == id {
			return s
		}
	}
	return nil
}

func (m *Model) openExternal() tea.Cmd {
	p := m.panes[m.active]
	e, ok := p.current()
	if !ok || e.Name == ".." {
		return nil
	}
	full := p.fs.Join(p.cwd, e.Name)
	if e.IsDir {
		if !p.fs.IsRemote() {
			if err := m.openDefault(full); err != nil { // Explorer
				m.setErr(err)
			}
			return nil
		}
		m.setErr(errors.New("server directories cannot be opened, Enter goes into them"))
		return nil
	}
	if !p.fs.IsRemote() {
		return m.startExternal(full, e.Name)
	}
	for _, s := range m.edits {
		if s.rpath == full {
			return m.startExternal(s.local, e.Name)
		}
	}
	sum := sha256.Sum256([]byte(m.host + "\x00" + full))
	local := filepath.Join(m.editDir, hex.EncodeToString(sum[:6]), transfer.WindowsSafeName(e.Name))
	m.editSeq++
	s := &editSession{id: m.editSeq, fs: p.fs, rpath: full, local: local, name: e.Name}
	m.setStatus("downloading " + e.Name + " …")
	return func() tea.Msg {
		server, err := remoteStamp(s.fs, s.rpath)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(local), 0o755)
		}
		if err == nil {
			_, err = transfer.CopyFile(context.Background(), s.fs, fsys.NewLocal(), s.rpath, local, nil)
		}
		if err != nil {
			return editOpenedMsg{err: err}
		}
		s.server = server
		s.synced, err = localStamp(local)
		s.seen = s.synced
		return editOpenedMsg{s: s, err: err}
	}
}

// startExternal opens a local path in the default app or the text editor,
// depending on its type.
func (m *Model) startExternal(p, name string) tea.Cmd {
	if open.PrefersApp(p) {
		if err := m.openDefault(p); err != nil {
			m.setErr(fmt.Errorf("%s: %w", name, err))
		}
		return nil
	}
	cmd, terminal := open.Editor(m.cfg.Editor, p)
	return m.launch(cmd, terminal)
}

func (m *Model) onEditMsg(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case editOpenedMsg:
		if msg.err != nil {
			m.setErr(fmt.Errorf("download for editing: %w", msg.err))
			return nil
		}
		m.edits = append(m.edits, msg.s)
		m.setStatus("opened a copy of " + msg.s.name + ", every save is uploaded")
		return tea.Batch(m.startExternal(msg.s.local, msg.s.name), m.scheduleEditTick())
	case editorDoneMsg:
		if msg.err != nil {
			m.setErr(fmt.Errorf("editor: %w", msg.err))
		}
		return nil
	case editTickMsg:
		m.editTicking = false
		return tea.Batch(m.checkEdits(), m.scheduleEditTick())
	case editUploadedMsg:
		s := m.editAt(msg.id)
		if s == nil {
			return nil
		}
		s.busy = false
		if msg.err != nil {
			m.setErr(fmt.Errorf("upload %s: %w", s.name, msg.err))
			s.skip = s.seen // do not retry the same state in a loop
			return nil
		}
		s.server, s.synced = msg.server, msg.synced
		m.setStatus(fmt.Sprintf("↑ %s uploaded %s%s", s.name, time.Now().Format("15:04:05"), msg.note))
		return m.reload(1)
	case editConflictMsg:
		s := m.editAt(msg.id)
		if s == nil {
			return nil
		}
		s.busy, s.conflict = false, true
		return m.editConflictMenu(s, msg.reason)
	}
	return nil
}

func (m *Model) scheduleEditTick() tea.Cmd {
	if m.editTicking || len(m.edits) == 0 {
		return nil
	}
	m.editTicking = true
	return m.tick()
}

// checkEdits uploads copies that changed and then stayed unchanged for a
// moment (editors often write a file in several steps).
func (m *Model) checkEdits() tea.Cmd {
	var cmds []tea.Cmd
	now := time.Now()
	for _, s := range m.edits {
		if s.busy || s.conflict {
			continue
		}
		cur, err := localStamp(s.local)
		if err != nil { // some editors replace the file while saving
			continue
		}
		if cur != s.seen {
			s.seen, s.changedAt = cur, now
			continue
		}
		if cur == s.synced || cur == s.skip || now.Sub(s.changedAt) < m.editDebounce {
			continue
		}
		s.busy = true
		cmds = append(cmds, m.uploadEdit(s, false, ""))
	}
	return tea.Batch(cmds...)
}

// uploadEdit uploads the copy to target (the original path if empty). Unless
// force is set it first checks that the server file is still the version the
// copy is based on. The server version is backed up before it is replaced.
func (m *Model) uploadEdit(s *editSession, force bool, target string) tea.Cmd {
	f, local, expect, id := s.fs, s.local, s.server, s.id
	dst := s.rpath
	if target != "" {
		dst = target
	}
	bk := syncer.NewBackup(m.cfg.BackupRoot(), time.Now())
	root, keep := m.cfg.BackupRoot(), m.cfg.SyncBackups
	return func() tea.Msg {
		ctx := context.Background()
		cur, err := remoteStamp(f, dst)
		exists := err == nil
		if target == "" && !force {
			switch {
			case !exists:
				return editConflictMsg{id: id, reason: "was deleted on the server"}
			case cur != expect:
				return editConflictMsg{id: id, reason: "was changed on the server since you opened it"}
			}
		}
		note := ""
		if exists {
			if err := bk.Save(ctx, f, dst, "server", f.Base(dst)); err != nil {
				return editUploadedMsg{id: id, err: fmt.Errorf("backup: %w", err)}
			}
			_ = syncer.PruneBackups(root, keep)
			note = " (previous server version in backup)"
		}
		synced, err := localStamp(local)
		if err != nil {
			return editUploadedMsg{id: id, err: err}
		}
		if _, err := transfer.CopyFile(ctx, fsys.NewLocal(), f, local, dst, nil); err != nil {
			return editUploadedMsg{id: id, err: err}
		}
		if target != "" { // conflict copy: the copy now follows the server again
			if _, err := transfer.CopyFile(ctx, f, fsys.NewLocal(), s.rpath, local, nil); err != nil {
				return editUploadedMsg{id: id, err: err}
			}
			synced, _ = localStamp(local)
			server, err := remoteStamp(f, s.rpath)
			return editUploadedMsg{id: id, server: server, synced: synced,
				note: ", your version saved as " + f.Base(dst) + ", the copy shows the server version again", err: err}
		}
		server, err := remoteStamp(f, dst)
		return editUploadedMsg{id: id, server: server, synced: synced, note: note, err: err}
	}
}

func (m *Model) editConflictMenu(s *editSession, reason string) tea.Cmd {
	conflictPath := path.Join(path.Dir(s.rpath), syncer.ConflictName(s.name, time.Now()))
	m.openMenu(s.name+" "+reason+". Your saved version was NOT uploaded.", []menuItem{
		{key: "o", label: "Overwrite the server with my version (server version goes to the backup)",
			run: func(m *Model) tea.Cmd {
				s.conflict, s.busy = false, true
				return m.uploadEdit(s, true, "")
			}},
		{key: "k", label: "Keep the server version, upload mine as " + path.Base(conflictPath),
			run: func(m *Model) tea.Cmd {
				s.conflict, s.busy = false, true
				return m.uploadEdit(s, true, conflictPath)
			}},
		{key: "d", label: "Show differences (- mine, + server)", keep: true,
			run: func(m *Model) tea.Cmd { return m.editDiff(s) }},
		{key: "l", label: "Decide later (asks again at the next save)",
			run: func(m *Model) tea.Cmd {
				s.conflict, s.skip = false, s.seen
				m.setStatus(s.name + ": not uploaded")
				return nil
			}},
	}, 3)
	return nil
}

func (m *Model) editDiff(s *editSession) tea.Cmd {
	id := "editdiff:" + s.local
	m.viewer = &viewer{path: id, name: "diff " + s.name, loading: true, match: -1}
	m.viewerReturn = modeMenu
	m.mode = modeViewer
	f, rpath, local, max := s.fs, s.rpath, s.local, m.cfg.ViewerMaxBytes
	return func() tea.Msg {
		ls, err := localStamp(local)
		if err != nil {
			return viewLoadedMsg{path: id, err: err}
		}
		mine, cutA, err := readAll(fsys.NewLocal(), local, ls.size, max)
		if err != nil {
			return viewLoadedMsg{path: id, err: err}
		}
		rs, err := remoteStamp(f, rpath)
		server, cutB := "", false
		if err == nil {
			server, cutB, err = readAll(f, rpath, rs.size, max)
		}
		if err != nil {
			return viewLoadedMsg{path: id, err: err}
		}
		doc := diffDocument(strings.TrimPrefix(rpath, "/"), mine, server, cutA || cutB)
		doc.Kind = "- mine  + server"
		return viewLoadedMsg{path: id, doc: doc}
	}
}
