package ui

import (
	"strconv"
	"strings"

	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// "/" jumps while typing: each letter moves the cursor to the first name
// that starts with the typed text (case does not matter). If no name starts
// with it, the first name that contains it. Enter stays there, Esc goes back.

func (m *Model) openJump() {
	m.mode = modeJump
	m.jumpText = ""
	m.jumpStart = m.panes[m.active].cursor
	m.jumpMiss = false
}

// jumpMatches returns the indices of entries that start with the typed text,
// or, if there are none, that contain it.
func (m *Model) jumpMatches() []int {
	return matchNames(m.panes[m.active].entries, m.jumpText)
}

// matchNames returns the indices of the entries whose name starts with text
// (case does not matter), or, if there are none, that contain it.
func matchNames(entries []fsys.Entry, text string) []int {
	t := strings.ToLower(text)
	if t == "" {
		return nil
	}
	var prefix, contains []int
	for i, e := range entries {
		if e.Name == ".." {
			continue
		}
		n := strings.ToLower(e.Name)
		switch {
		case strings.HasPrefix(n, t):
			prefix = append(prefix, i)
		case strings.Contains(n, t):
			contains = append(contains, i)
		}
	}
	if len(prefix) > 0 {
		return prefix
	}
	return contains
}

func (m *Model) jumpFirst() {
	p := m.panes[m.active]
	if m.jumpText == "" {
		p.cursor, m.jumpMiss = m.jumpStart, false
		return
	}
	ms := m.jumpMatches()
	m.jumpMiss = len(ms) == 0
	if !m.jumpMiss {
		p.cursor = ms[0]
	}
}

// jumpNext moves to the next (dir 1) or previous (dir -1) match, wrapping
// around at the end of the list.
func (m *Model) jumpNext(dir int) {
	p := m.panes[m.active]
	ms := m.jumpMatches()
	if len(ms) == 0 {
		return
	}
	if dir > 0 {
		for _, i := range ms {
			if i > p.cursor {
				p.cursor = i
				return
			}
		}
		p.cursor = ms[0]
		return
	}
	for j := len(ms) - 1; j >= 0; j-- {
		if ms[j] < p.cursor {
			p.cursor = ms[j]
			return
		}
	}
	p.cursor = ms[len(ms)-1]
}

func (m *Model) typeJumpKey(k tea.KeyMsg) tea.Cmd {
	p := m.panes[m.active]
	switch k.String() {
	case "esc":
		p.cursor = m.jumpStart
		p.clamp()
		m.mode = modeNormal
		return nil
	case "enter":
		p.anchor = p.cursor
		m.mode = modeNormal
		return nil
	case "down", "tab", "ctrl+n":
		m.jumpNext(1)
		return nil
	case "up", "shift+tab", "ctrl+p":
		m.jumpNext(-1)
		return nil
	case "backspace":
		if r := []rune(m.jumpText); len(r) > 0 {
			m.jumpText = string(r[:len(r)-1])
		}
		m.jumpFirst()
		return nil
	}
	if k.Type == tea.KeyRunes || k.Type == tea.KeySpace {
		m.jumpText += string(k.Runes)
		m.jumpFirst()
	}
	return nil
}

func (m *Model) jumpView(inner int) string {
	line := titleStyle.Render("Jump to: ") + m.jumpText + "▏"
	if m.jumpMiss {
		line += "  " + errStyle.Render("no name contains \""+m.jumpText+"\"")
	} else if n := len(m.jumpMatches()); n > 1 {
		line += "  " + dimStyle.Render(strconv.Itoa(n)+" matches")
	}
	return line + "\n" + hints(inner, "↑↓", "other matches", "Enter", "stay here", "Esc", "back")
}
