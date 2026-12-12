package ui

import (
	"time"

	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// The panes follow their directories: a file that a job, a program or a
// colleague creates, changes or deletes shows up without Ctrl+r. Every second
// ferry checks whether a pane is due (by default local directories every
// second, server directories every 3 seconds, see refresh_local_seconds and
// refresh_remote_seconds) and reads the listing. Only a changed listing
// replaces the pane, so the cursor, the marks and the scroll position stay
// where they are. Nothing is read while a dialog, the viewer, the editor or a
// transfer is active, and a failing read is ignored quietly: the next check
// tries again, and Ctrl+r still shows the error.

const refreshTickEvery = time.Second

type (
	refreshTickMsg struct{}
	refreshedMsg   struct {
		pane    int
		path    string
		entries []fsys.Entry
		err     error
	}
)

func defaultRefreshTick() tea.Cmd {
	return tea.Tick(refreshTickEvery, func(time.Time) tea.Msg { return refreshTickMsg{} })
}

func (m *Model) onRefreshTick() tea.Cmd {
	cmds := []tea.Cmd{m.refreshTick()}
	if !m.cfg.AutoRefresh || m.mode != modeNormal && m.mode != modeTransfer {
		return tea.Batch(cmds...)
	}
	for i, p := range m.panes {
		every := time.Duration(m.cfg.RefreshLocalSeconds) * time.Second
		if p.fs.IsRemote() {
			every = time.Duration(m.cfg.RefreshRemoteSeconds) * time.Second
		}
		if p.cwd == "" || p.loading || m.refreshing[i] || time.Since(m.lastRefresh[i]) < every {
			continue
		}
		m.refreshing[i] = true
		m.lastRefresh[i] = time.Now()
		f, dir := p.fs, p.cwd
		cmds = append(cmds, func() tea.Msg {
			es, err := f.ReadDir(dir)
			return refreshedMsg{pane: i, path: dir, entries: es, err: err}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) onRefreshed(msg refreshedMsg) {
	m.refreshing[msg.pane] = false
	p := m.panes[msg.pane]
	if msg.err != nil || msg.path != p.cwd || p.loading {
		return
	}
	if sameListing(p.all, msg.entries) {
		return
	}
	p.setEntries(msg.entries, p.currentName())
}

// sameListing reports whether two listings hold the same entries, in any order.
func sameListing(a, b []fsys.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	byName := make(map[string]fsys.Entry, len(a))
	for _, e := range a {
		byName[e.Name] = e
	}
	for _, e := range b {
		o, ok := byName[e.Name]
		if !ok || o.Size != e.Size || o.Mode != e.Mode || o.IsDir != e.IsDir || o.IsLink != e.IsLink || !o.ModTime.Equal(e.ModTime) {
			return false
		}
	}
	return true
}
