package ui

import (
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// t shows the shells as tabs. ← → choose, Enter opens the chosen shell (on
// "+ new" a new one), n opens a new one in the current directory, 1–9 open
// that shell, k keeps the chosen one after ferry ends (or not any more), x
// closes it after a question.

func (m *Model) openShellTabs() tea.Cmd {
	if _, ok := m.runners[m.active].(starter); !ok && len(m.shells) == 0 {
		m.setErr(errors.New("no shells running, Ctrl+t opens one"))
		return nil
	}
	m.shellCursor = len(m.shells) // "+ new"
	for i, s := range m.shells {
		if s.ID == m.lastShell {
			m.shellCursor = i
		}
	}
	m.mode = modeShells
	return nil
}

func (m *Model) shellTabsKey(k tea.KeyMsg) tea.Cmd {
	n := len(m.shells)
	switch s := k.String(); s {
	case "esc", "t":
		m.mode = modeNormal
	case "left", "h", "shift+tab":
		m.shellCursor = (m.shellCursor + n) % (n + 1)
	case "right", "l", "tab":
		m.shellCursor = (m.shellCursor + 1) % (n + 1)
	case "enter":
		m.mode = modeNormal
		if m.shellCursor < n {
			return m.attachShell(m.shells[m.shellCursor])
		}
		return m.newShell(m.active)
	case "n":
		m.mode = modeNormal
		return m.newShell(m.active)
	case "x":
		if m.shellCursor >= n {
			return nil
		}
		sh := m.shells[m.shellCursor]
		what := "Close shell"
		if sh.Kept() {
			what = "Close the kept shell"
		}
		m.openConfirm(fmt.Sprintf("%s %d in %s? Programs running in it are stopped.", what, sh.ID, m.shellPlace(sh)),
			func(m *Model) tea.Cmd {
				m.endShell(sh)
				m.setStatus(fmt.Sprintf("shell %d closed", sh.ID))
				return nil
			})
	case "k":
		if m.shellCursor >= n {
			return nil
		}
		if err := m.toggleKeep(m.shells[m.shellCursor]); err != nil {
			m.setErr(err)
		}
	default:
		if len(s) == 1 && s[0] >= '1' && s[0] <= '9' {
			if sh := m.shellByID(int(s[0] - '0')); sh != nil {
				m.mode = modeNormal
				return m.attachShell(sh)
			}
		}
	}
	return nil
}

func (m *Model) shellTabsView(inner int) string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("Shells (%d)", len(m.shells))) + "\n")
	var chips []string
	for i, s := range m.shells {
		label := fmt.Sprintf(" %d %s%s ", s.ID, truncLeft(m.shellPlace(s), 30), keptMark(s))
		switch {
		case i == m.shellCursor:
			label = tabStyle.Render(label)
		case s.Unseen():
			label = dimStyle.Render(strings.TrimRight(label, " ")) + tabDotStyle.Render("●")
		default:
			label = dimStyle.Render(label)
		}
		chips = append(chips, label)
	}
	plus := " + new in " + m.location(m.active) + " "
	if m.shellCursor == len(m.shells) {
		plus = tabStyle.Render(plus)
	} else {
		plus = dimStyle.Render(plus)
	}
	chips = append(chips, plus)
	b.WriteString(ansi.Truncate(strings.Join(chips, " "), inner, "…") + "\n")
	detail := "Enter opens a new shell here"
	if m.shellCursor < len(m.shells) {
		s := m.shells[m.shellCursor]
		state := "running"
		switch {
		case s.lost:
			state = "away until the reconnect"
		case s.Unseen():
			state = "new output"
		}
		if s.Kept() {
			state += " · kept after ferry closes"
		}
		detail = fmt.Sprintf("%s · %s · since %s", m.shellPlace(s), state, m.shellAge(s))
		if s.ID == m.lastShell {
			detail += " · last"
		}
	}
	b.WriteString(dimStyle.Render(truncLeft(detail, inner)) + "\n")
	b.WriteString(hints(inner, "←→", "choose", "Enter", "open", "n", "new", "1–9", "open", "k", "keep", "x", "close", "Esc", "back"))
	return b.String()
}
