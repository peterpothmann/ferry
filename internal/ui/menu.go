package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type menuItem struct {
	key   string
	label string
	run   func(m *Model) tea.Cmd
	keep  bool // menu stays open (e.g. "show differences" returns to it)
}

type menuState struct {
	title  string
	items  []menuItem
	cursor int
	cancel int // item run on Esc, -1 = just close
	ret    mode
}

func (m *Model) openMenu(title string, items []menuItem, cancel int) {
	ret := m.mode
	if ret == modeMenu || ret == modeInput || ret == modeConfirm {
		ret = modeNormal
	}
	m.menu = &menuState{title: title, items: items, cancel: cancel, ret: ret}
	m.mode = modeMenu
}

func (m *Model) runMenuItem(i int) tea.Cmd {
	mn := m.menu
	if i < 0 || i >= len(mn.items) {
		m.menu = nil
		m.mode = mn.ret
		return nil
	}
	it := mn.items[i]
	if !it.keep {
		m.menu = nil
	}
	m.mode = mn.ret
	return it.run(m)
}

func (m *Model) menuKey(k tea.KeyMsg) tea.Cmd {
	mn := m.menu
	s := k.String()
	// item shortcuts win over navigation, "k" may mean "keep"
	for i, it := range mn.items {
		if it.key == s {
			return m.runMenuItem(i)
		}
	}
	switch s {
	case "up", "k":
		if mn.cursor > 0 {
			mn.cursor--
		}
	case "down", "j":
		if mn.cursor < len(mn.items)-1 {
			mn.cursor++
		}
	case "enter":
		return m.runMenuItem(mn.cursor)
	case "esc", "ctrl+c":
		return m.runMenuItem(mn.cancel)
	}
	return nil
}

func (m *Model) menuView(inner int) string {
	mn := m.menu
	var b strings.Builder
	b.WriteString(titleStyle.Render(ansi.Truncate(mn.title, inner, "…")))
	for i, it := range mn.items {
		line := padRight(ansi.Truncate(" "+keyStyle.Render(padRight(it.key, 6))+" "+it.label, inner, "…"), inner)
		if i == mn.cursor {
			line = plainStyle.Background(cursorBgActive).Render(ansi.Strip(line))
		}
		b.WriteString("\n" + line)
	}
	b.WriteString("\n" + hints(inner, "↑↓", "choose", "Enter", "run", "Esc", "cancel"))
	return b.String()
}

// contextMenu lists what can be done with the entry under the cursor.
func (m *Model) contextMenu() {
	p := m.panes[m.active]
	e, ok := p.current()
	key := func(k string) func(m *Model) tea.Cmd {
		return func(m *Model) tea.Cmd { return m.paneKey(k) }
	}
	var items []menuItem
	title := m.location(m.active)
	marked, size := p.selectionSize()
	switch {
	case marked > 0 && ok && p.selected[e.Name]:
		// several entries: only actions that make sense for all of them
		title = fmt.Sprintf("%d marked entries (%s)", marked, humanSize(size))
		items = []menuItem{
			{key: "c", label: "Copy to the other side", run: key("c")},
			{key: "m", label: "Move to the other side", run: key("m")},
			{key: "d", label: "Delete", run: key("d")},
			{key: "u", label: "Unmark all", run: func(m *Model) tea.Cmd {
				m.panes[m.active].selected = map[string]bool{}
				return nil
			}},
		}
	case !ok || e.Name == "..":
		items = []menuItem{
			{key: "n", label: "New directory", run: key("n")},
			{key: "f", label: "New file", run: key("f")},
			{key: ":", label: "Run a command here", run: key(":")},
			{key: "ctrl+t", label: "Open a shell here", run: key("ctrl+t")},
		}
		if !m.localOnly {
			items = append(items, menuItem{key: "s", label: "Compare and sync with the other side", run: key("s")})
		}
	case e.IsDir:
		title = e.Name + "/"
		items = []menuItem{
			{key: "enter", label: "Open", run: key("enter")},
			{key: "c", label: "Copy to the other side", run: key("c")},
			{key: "m", label: "Move to the other side", run: key("m")},
			{key: "r", label: "Rename", run: key("r")},
			{key: "d", label: "Delete", run: key("d")},
		}
		if !p.fs.IsRemote() {
			items = append(items, menuItem{key: "p", label: "Open in Explorer", run: key("p")})
		}
	default:
		title = e.Name
		items = []menuItem{
			{key: "o", label: "Open here (text as a tab, e edits it; images and documents in their app)", run: key("o")},
			{key: "p", label: "Open in the program of the system" + map[bool]string{true: ", saves are uploaded", false: ""}[p.fs.IsRemote()], run: key("p")},
			{key: "c", label: "Copy to the other side", run: key("c")},
			{key: "m", label: "Move to the other side", run: key("m")},
			{key: "r", label: "Rename", run: key("r")},
			{key: "d", label: "Delete", run: key("d")},
		}
	}
	if ok && e.Name != ".." {
		items = append(items,
			menuItem{key: "ctrl+c", label: "Copy, then Ctrl+v pastes it into any directory", run: key("ctrl+c")},
			menuItem{key: "ctrl+x", label: "Cut, then Ctrl+v moves it into any directory", run: key("ctrl+x")})
	}
	if m.fclip != nil {
		items = append(items, menuItem{key: "ctrl+v", label: fmt.Sprintf("Paste %d item(s) here", len(m.fclip.paths)), run: key("ctrl+v")})
	}
	m.openMenu(title, items, -1)
}

// ---- mouse -------------------------------------------------------------

type clickInfo struct {
	pane, idx int
	at        time.Time
}

func (m *Model) onMouse(msg tea.MouseMsg) tea.Cmd {
	wheel := 0
	if msg.Action == tea.MouseActionPress {
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			wheel = -3
		case tea.MouseButtonWheelDown:
			wheel = 3
		}
	}
	// Dragging marks text in the viewer and the editor. Everywhere else
	// only presses count.
	switch {
	case m.mode == modeViewer && m.viewer != nil:
		m.viewerMouse(msg, wheel)
		return nil
	case m.mode == modeEditor && m.editor != nil:
		m.editorMouse(msg, wheel)
		return nil
	case msg.Action != tea.MouseActionPress:
		return nil
	}
	switch m.mode {
	case modeNormal:
		return m.paneMouse(msg, wheel)
	case modeSync:
		s := m.syncv
		if wheel != 0 {
			s.move(wheel)
		} else if msg.Button == tea.MouseButtonLeft && s.busy == "" {
			if vi := s.offset + msg.Y - 2; msg.Y >= 2 && vi < len(s.visible) {
				s.cursor = vi
			}
		}
	case modeMenu:
		if msg.Button == tea.MouseButtonLeft {
			if i := msg.Y - m.dialogTop() - 2; i >= 0 && i < len(m.menu.items) {
				return m.runMenuItem(i)
			}
		}
	}
	return nil
}

// dialogTop is the screen row of the dialog's top border.
func (m *Model) dialogTop() int {
	d := m.dialogView()
	if m.viewer != nil || m.syncv != nil || m.linksOpen || m.editor != nil {
		return m.height - lipgloss.Height(d)
	}
	return m.paneHeight()
}

func (m *Model) paneMouse(msg tea.MouseMsg, wheel int) tea.Cmd {
	ph := m.paneHeight()
	if msg.Y >= ph {
		return nil
	}
	i := 0
	if msg.X >= m.width/2 {
		i = 1
	}
	p := m.panes[i]
	if wheel != 0 {
		p.move(wheel)
		return nil
	}
	if msg.Button != tea.MouseButtonLeft && msg.Button != tea.MouseButtonRight {
		return nil
	}
	m.active = i
	row, rows := msg.Y-2, ph-4
	onEntry := row >= 0 && row < rows && p.offset+row < len(p.entries)
	if onEntry {
		idx := p.offset + row
		last := m.lastClick
		p.cursor = idx
		m.lastClick = clickInfo{pane: i, idx: idx, at: time.Now()}
		if msg.Button == tea.MouseButtonLeft {
			switch {
			case msg.Shift: // range from the last click
				p.selectRange(p.anchor, idx)
				return nil
			case msg.Ctrl: // mark or unmark one entry
				p.toggle(p.currentName())
				p.anchor = idx
				return nil
			}
			p.anchor = idx
			if last.pane == i && last.idx == idx && time.Since(last.at) < 400*time.Millisecond {
				m.lastClick = clickInfo{}
				return m.paneKey("enter")
			}
		}
	}
	if msg.Button == tea.MouseButtonRight {
		if onEntry && !p.selected[p.currentName()] { // like Explorer
			p.selected = map[string]bool{}
		}
		if !onEntry {
			p.cursor = -1 // context menu for the directory itself
			defer p.clamp()
		}
		m.contextMenu()
	}
	return nil
}
