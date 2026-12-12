package ui

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"ferry/internal/fsys"
	"ferry/internal/open"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Files opened with o stay open as tabs. Esc goes back to the panes and
// leaves the tab open, x closes it. In the viewer ← →, Tab and 1–9 switch
// between the files, in the panes o on a directory returns to the last one.
// e in the viewer edits the file in the editor, which has to be closed (saved
// or discarded) before any other tab can be shown. The tabs follow their
// files in the background (see follow.go), ● marks the ones that grew since
// you looked.
//
// Diffs and command output are not tabs, Esc closes them as before.

const maxTabs = 9

var (
	tabStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("230"))
	tabDotStyle = selStyle
)

// openKey is o in the panes. A text file opens as a tab, images, PDF
// and Office files open in their app (the viewer cannot show them). On a
// directory it goes back to the tab shown last.
func (m *Model) openKey() tea.Cmd {
	p := m.panes[m.active]
	e, ok := p.current()
	switch {
	case !ok || e.IsDir || e.Name == "..":
		return m.lastTab()
	case open.IsAppType(e.Name) && !strings.HasSuffix(strings.ToLower(e.Name), ".svg"):
		return m.openExternal()
	case isNetCDF(e.Name) && m.runners[m.active] != nil && m.run == nil:
		// the header says what the file holds, the bytes do not
		return m.startRun(m.active, "ncdump -h "+shellWord(e.Name))
	}
	return m.openViewer()
}

// isNetCDF tells by the name whether a file is NetCDF.
func isNetCDF(name string) bool {
	switch strings.ToLower(name[strings.LastIndexByte(name, '.')+1:]) {
	case "nc", "nc4", "netcdf", "cdf":
		return true
	}
	return false
}

// openViewer shows the file under the cursor, in its tab if it is open already.
func (m *Model) openViewer() tea.Cmd {
	p := m.panes[m.active]
	e, ok := p.current()
	if !ok || e.IsDir {
		return nil
	}
	return m.openTab(p.fs, p.fs.Join(p.cwd, e.Name), e.Name, e.Size)
}

// openTab shows path in its tab, a new one if it is not open yet.
func (m *Model) openTab(f fsys.FS, path, name string, size int64) tea.Cmd {
	if v := m.tabFor(f.IsRemote(), path); v != nil {
		m.showTab(v)
		m.applyFind(v)
		if !v.follow && !v.loading && !v.polling { // paused: show the file as it is now
			v.polling = true
			return loadView(v, m.cfg.ViewerMaxBytes, v.tail, true, m.cfg.ViewerStyle)
		}
		return nil
	}
	v := &viewer{fs: f, path: path, name: name, size: size, loading: true, match: -1, tab: true, follow: true}
	m.markdownLayout(v)
	if len(m.tabs) >= maxTabs { // drop the one shown longest ago
		m.closeTab(slices.MinFunc(m.tabs, func(a, b *viewer) int { return a.seen - b.seen }))
	}
	m.tabs = append(m.tabs, v)
	m.showTab(v)
	return tea.Batch(loadView(v, m.cfg.ViewerMaxBytes, false, false, m.cfg.ViewerStyle), m.startViewTick())
}

func (m *Model) tabFor(remote bool, path string) *viewer {
	for _, v := range m.tabs {
		if v.fs.IsRemote() == remote && v.path == path {
			return v
		}
	}
	return nil
}

func (m *Model) showTab(v *viewer) {
	m.tabSeq++
	v.seen, v.unseen = m.tabSeq, false
	if m.mode != modeViewer || m.viewer == nil || !m.viewer.tab { // switching files keeps where Esc goes
		m.viewerReturn = modeNormal
	}
	m.viewer = v
	m.mode = modeViewer
}

// hideViewer goes back to the panes, the tab stays open.
func (m *Model) hideViewer() {
	m.viewer = nil
	m.mode = m.viewerReturn
}

// closeTab closes a tab. If it was shown, the tab next to it takes its place,
// after the last one the panes come back.
func (m *Model) closeTab(v *viewer) {
	i := slices.Index(m.tabs, v)
	if i < 0 {
		return
	}
	m.tabs = slices.Delete(m.tabs, i, i+1)
	if m.viewer != v {
		return
	}
	if len(m.tabs) == 0 {
		m.hideViewer()
		return
	}
	m.showTab(m.tabs[min(i, len(m.tabs)-1)])
}

// switchTab moves by d tabs, wrapping around.
func (m *Model) switchTab(d int) {
	n := len(m.tabs)
	if i := slices.Index(m.tabs, m.viewer); i >= 0 && n > 1 {
		m.showTab(m.tabs[((i+d)%n+n)%n])
	}
}

// lastTab is o on a directory: back to the file shown last.
func (m *Model) lastTab() tea.Cmd {
	if len(m.tabs) == 0 {
		m.setErr(errors.New("no files open, o on a file opens one"))
		return nil
	}
	m.showTab(slices.MaxFunc(m.tabs, func(a, b *viewer) int { return a.seen - b.seen }))
	return nil
}

// leaveEditor closes the editor. When it was opened from a tab, that tab is
// shown again and read anew, because the file changed. Otherwise the panes
// come back.
func (m *Model) leaveEditor() tea.Cmd {
	m.editor = nil
	reload := tea.Batch(m.reload(0), m.reload(1))
	v := m.editTab
	if !m.backToTab() {
		m.mode = modeNormal
		return reload
	}
	if v.loading || v.polling {
		return reload
	}
	v.polling = true
	return tea.Batch(reload, loadView(v, m.cfg.ViewerMaxBytes, v.tail, true, m.cfg.ViewerStyle))
}

// backToTab shows the tab the editor was opened from, if it still is open.
// It reports whether there was one.
func (m *Model) backToTab() bool {
	v := m.editTab
	m.editTab = nil
	if v == nil || !slices.Contains(m.tabs, v) || m.mode == modeViewer {
		return false
	}
	m.showTab(v)
	return true
}

// tabKey handles the keys that only file tabs know. It reports whether the
// key was used.
func (m *Model) tabKey(v *viewer, k string) (tea.Cmd, bool) {
	switch k {
	case "esc":
		m.hideViewer()
		if v.err != nil { // the file never loaded, nothing to come back to
			m.closeTab(v)
		}
	case "x", "ctrl+w":
		m.closeTab(v)
	case "tab", "right":
		if k == "right" && len(m.tabs) < 2 { // one file: → scrolls sideways
			return nil, false
		}
		m.switchTab(1)
	case "shift+tab", "left":
		if k == "left" && len(m.tabs) < 2 {
			return nil, false
		}
		m.switchTab(-1)
	case "F":
		v.follow = !v.follow
		if !v.follow {
			m.setStatus("paused: " + v.name + " is not read again until F")
			return nil, true
		}
		m.setStatus("following " + v.name)
		v.lastPoll = v.lastPoll.AddDate(-1, 0, 0) // check right away
		return m.startViewTick(), true
	default:
		if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
			if i := int(k[0] - '1'); i < len(m.tabs) {
				m.showTab(m.tabs[i])
			}
			return nil, true
		}
		return nil, false
	}
	return nil, true
}

// tabChips are the labels of the tab bar, the shown tab first in tabStyle.
// Names are shortened so all tabs fit into width.
func (m *Model) tabChips(width int) []string {
	n := len(m.tabs)
	room := max(width/n-4, 6)
	chips := make([]string, n)
	for i, v := range m.tabs {
		label := fmt.Sprintf(" %d %s ", i+1, ansi.Truncate(v.name, room, "…"))
		switch {
		case v == m.viewer:
			label = tabStyle.Render(label)
		case v.unseen:
			label = dimStyle.Render(strings.TrimRight(label, " ")) + tabDotStyle.Render("●")
		default:
			label = dimStyle.Render(label)
		}
		chips[i] = label
	}
	return chips
}

// tabBar is the title line of the viewer when more than one file is open.
func (m *Model) tabBar() string {
	if len(m.tabs) < 2 || !m.viewer.tab {
		return ""
	}
	return strings.Join(m.tabChips(m.width*2/3), "") + "  "
}

// tabAt returns the tab under column x of the tab bar, or -1.
func (m *Model) tabAt(x int) int {
	if len(m.tabs) < 2 {
		return -1
	}
	at := 0
	for i, c := range m.tabChips(m.width * 2 / 3) {
		at += ansi.StringWidth(c)
		if x < at {
			return i
		}
	}
	return -1
}

// tabSummary is shown on the right of the status line in the panes, like
// the shells: one number per open file, ● after the ones that grew.
func (m *Model) tabSummary() string {
	if len(m.tabs) == 0 {
		return ""
	}
	ids := make([]string, len(m.tabs))
	for i, v := range m.tabs {
		ids[i] = strconv.Itoa(i + 1)
		if v.unseen {
			ids[i] += "●"
		}
	}
	return "files " + strings.Join(ids, " ") + " · o"
}
