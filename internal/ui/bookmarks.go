package ui

import (
	"fmt"
	"path"
	"strings"

	"ferry/internal/config"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func pathMatch(pattern, name string) (bool, error) { return path.Match(pattern, name) }

// jump moves only the active side to the bookmark. For a project pair, "="
// then opens the matching directory on the other side. A bookmark with one
// side only moves that side and makes it active.
func (m *Model) jump(b config.Bookmark) tea.Cmd {
	sides := [2]string{b.Local, b.Remote}
	i := m.active
	if sides[i] == "" {
		i = 1 - i
	}
	if sides[i] == "" {
		return nil
	}
	m.active = i
	msg := "→ " + b.Name
	if sides[1-i] != "" {
		msg += "  (= opens the other side of the pair)"
	}
	m.setStatus(msg)
	return m.load(i, m.expand(i, sides[i]), "")
}

func (m *Model) jumpKey(key string) tea.Cmd {
	b, ok := m.cfg.ByKey(m.host, key)
	if !ok {
		m.setErr(fmt.Errorf("no bookmark on key %q (b, then the last line saves one)", key))
		return nil
	}
	return m.jump(b)
}

// askBookmark stores both current directories as a project pair.
func (m *Model) askBookmark() tea.Cmd {
	local, remote := m.panes[0].cwd, m.panes[1].cwd
	def := m.panes[1].fs.Base(remote)
	return m.openInput("Bookmark name for  "+local+"  ↔  "+remote, def, func(m *Model, name string) tea.Cmd {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		return m.openInput("Quick-jump key (optional, e.g. 1–9)", "", func(m *Model, key string) tea.Cmd {
			key = strings.TrimSpace(key)
			if r := []rune(key); len(r) > 1 {
				key = string(r[0])
			}
			if key != "" { // a key belongs to one bookmark per host
				for _, i := range m.cfg.BookmarksFor(m.host) {
					if m.cfg.Bookmarks[i].Key == key {
						m.cfg.Bookmarks[i].Key = ""
					}
				}
			}
			m.cfg.Bookmarks = append(m.cfg.Bookmarks, config.Bookmark{
				Name: name, Key: key, Host: m.host, Local: local, Remote: remote,
			})
			if err := m.cfg.Save(); err != nil {
				m.setErr(fmt.Errorf("saving bookmark: %w", err))
				return nil
			}
			msg := "Bookmark saved: " + name
			if key != "" {
				msg += " (key " + key + ")"
			}
			m.setStatus(msg)
			return nil
		})
	})
}

func (m *Model) bookmarkItems() []int {
	f := strings.ToLower(strings.TrimSpace(m.bmFilter.Value()))
	var out []int
	for _, i := range m.cfg.BookmarksFor(m.host) {
		b := m.cfg.Bookmarks[i]
		hay := strings.ToLower(b.Name + " " + b.Local + " " + b.Remote)
		if f == "" || strings.Contains(hay, f) {
			out = append(out, i)
		}
	}
	return out
}

// bmAddRow tells whether the bookmark list ends with the line that saves
// the current directories: when no filter is typed.
func (m *Model) bmAddRow() bool { return strings.TrimSpace(m.bmFilter.Value()) == "" }

func (m *Model) bookmarksKey(k tea.KeyMsg) tea.Cmd {
	items := m.bookmarkItems()
	rows := len(items)
	if m.bmAddRow() {
		rows++
	}
	switch k.String() {
	case "esc":
		m.mode = modeNormal
		m.bmFilter.Blur()
		return nil
	case "up", "ctrl+p":
		if m.bmCursor > 0 {
			m.bmCursor--
		}
		return nil
	case "down", "ctrl+n":
		if m.bmCursor < rows-1 {
			m.bmCursor++
		}
		return nil
	case "enter":
		m.mode = modeNormal
		m.bmFilter.Blur()
		if m.bmCursor < len(items) {
			return m.jump(m.cfg.Bookmarks[items[m.bmCursor]])
		}
		if m.bmAddRow() {
			return m.askBookmark()
		}
		return nil
	case "delete":
		if m.bmCursor < len(items) {
			i := items[m.bmCursor]
			name := m.cfg.Bookmarks[i].Name
			m.cfg.Bookmarks = append(m.cfg.Bookmarks[:i], m.cfg.Bookmarks[i+1:]...)
			if err := m.cfg.Save(); err != nil {
				m.setErr(err)
			} else {
				m.setStatus("Bookmark deleted: " + name)
			}
			if m.bmCursor > 0 && m.bmCursor >= len(items)-1 {
				m.bmCursor--
			}
		}
		return nil
	}
	var cmd tea.Cmd
	m.bmFilter, cmd = m.bmFilter.Update(k)
	m.bmCursor = 0
	return cmd
}

func (m *Model) bookmarksView(inner int) string {
	items := m.bookmarkItems()
	var b strings.Builder
	b.WriteString(titleStyle.Render("Bookmarks") + "\n" + m.bmFilter.View() + "\n")
	rows := len(items)
	if m.bmAddRow() {
		rows++
	}
	const maxRows = 8
	start := 0
	if m.bmCursor >= maxRows {
		start = m.bmCursor - maxRows + 1
	}
	for r := start; r < rows && r < start+maxRows; r++ {
		if r == len(items) { // the last line saves the current directories
			line := padRight(ansi.Truncate("+ save both current directories as a bookmark", inner, "…"), inner)
			if r == m.bmCursor {
				line = plainStyle.Background(cursorBgActive).Render(line)
			} else {
				line = dimStyle.Render(line)
			}
			b.WriteString(line + "\n")
			continue
		}
		bm := m.cfg.Bookmarks[items[r]]
		key := bm.Key
		if key == "" {
			key = " "
		}
		sides := bm.Local
		switch {
		case bm.Local != "" && bm.Remote != "":
			sides = bm.Local + "  ↔  " + bm.Remote
		case bm.Remote != "":
			sides = bm.Remote
		}
		line := fmt.Sprintf("[%s] %-18s %s", key, ansi.Truncate(bm.Name, 18, "…"), sides)
		line = padRight(ansi.Truncate(line, inner, "…"), inner)
		if r == m.bmCursor {
			line = plainStyle.Background(cursorBgActive).Render(line)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString(hints(inner, "↑↓", "select", "Enter", "jump", "Del", "delete", "Esc", "close"))
	return b.String()
}

func (m *Model) quickJumpView(inner int) string {
	var parts []string
	for _, i := range m.cfg.BookmarksFor(m.host) {
		if b := m.cfg.Bookmarks[i]; b.Key != "" {
			parts = append(parts, keyStyle.Render(b.Key)+" "+b.Name)
		}
	}
	line := "Press a bookmark key (Esc = cancel)"
	if len(parts) > 0 {
		line += "\n" + ansi.Truncate(strings.Join(parts, "   "), inner, "…")
	}
	return line
}

// mirror opens, on the other side, the directory that corresponds to the
// active directory according to the project pair or sync link it belongs to.
// When only the other side is inside a pair, the active side follows it
// instead, so = also leads into a linked directory from outside.
func (m *Model) mirror() tea.Cmd {
	src, dst := m.active, 1-m.active
	if target, ok := m.pairTarget(src); ok {
		focus := m.panes[src].currentName()
		m.active = dst
		return m.loadNearest(dst, target, focus)
	}
	if target, ok := m.pairTarget(dst); ok {
		return m.loadNearest(src, target, m.panes[dst].currentName())
	}
	m.setErr(fmt.Errorf("%s is not inside any project pair or link (b, then its last line saves a pair, Ctrl+l makes a link)", m.panes[src].cwd))
	return nil
}

// pairTarget returns the directory on the other side that corresponds to the
// directory of pane src, after the project pairs (bookmarks) and the sync
// links. The innermost pair wins. The path is carried as a list of
// components, so \ and / never get mixed.
func (m *Model) pairTarget(src int) (string, bool) {
	dst := 1 - src
	sp := m.panes[src]
	if sp.cwd == "" {
		return "", false
	}
	bestLen := -1
	var target string
	consider := func(sides [2]string) {
		if sides[0] == "" || sides[1] == "" {
			return
		}
		if rel, ok := sp.fs.Rel(sides[src], sp.cwd); ok && len(sides[src]) > bestLen {
			bestLen, target = len(sides[src]), m.panes[dst].fs.JoinParts(sides[dst], rel)
		}
	}
	for _, i := range m.cfg.BookmarksFor(m.host) {
		b := m.cfg.Bookmarks[i]
		if b.Local != "" && b.Remote != "" {
			consider([2]string{m.expand(0, b.Local), m.expand(1, b.Remote)})
		}
	}
	if m.engine != nil {
		for _, s := range m.engine.States() {
			consider([2]string{s.Local, s.Remote})
		}
	}
	return target, bestLen >= 0
}
