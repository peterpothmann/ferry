package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Copying from the viewer: drag with the mouse or press Shift+↑↓ to mark
// lines, y or Ctrl+c copies them. y without marked lines copies everything
// the viewer has loaded. The text is what the viewer shows: a CSV file as the
// aligned table, JSON pretty-printed. e opens the file in the editor, where
// any part of the raw text can be copied.

func (v *viewer) marked(i int) bool {
	if !v.sel {
		return false
	}
	a, b := min(v.selA, v.selB), max(v.selA, v.selB)
	return i >= a && i <= b
}

func (v *viewer) clampLine(i int) int {
	return min(max(i, 0), max(len(v.doc.Plain)-1, 0))
}

// extendMark starts marking at the current search match or the top line,
// or moves the end of the marking by d lines and keeps it visible.
func (v *viewer) extendMark(d, h int) {
	if len(v.doc.Plain) == 0 {
		return
	}
	if !v.sel {
		start := v.y
		if v.match >= 0 {
			start = v.match
		}
		v.sel, v.selA, v.selB = true, start, start
		return
	}
	v.selB = v.clampLine(v.selB + d)
	v.showLine(v.selB, h)
}

// copyLines copies the marked lines, or all lines if none are marked.
func (m *Model) copyLines() {
	v := m.viewer
	if v.loading || len(v.doc.Plain) == 0 {
		return
	}
	a, b := 0, len(v.doc.Plain)-1
	if v.sel {
		a, b = min(v.selA, v.selB), max(v.selA, v.selB)
	}
	lines := v.doc.Plain[a : b+1]
	m.copyText(strings.Join(lines, "\n") + "\n")
	note := ""
	if !v.sel && v.cut {
		note = ", only the loaded part of the file"
	}
	m.setStatus(fmt.Sprintf("%d line(s) copied%s", len(lines), note))
	v.sel = false
}

// viewerMouse marks lines by dragging. The marking stays after releasing
// the button, y or Ctrl+c copies it. A plain click removes the marking.
func (m *Model) viewerMouse(msg tea.MouseMsg, wheel int) {
	v := m.viewer
	if msg.Y == 0 && msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && v.tab {
		if i := m.tabAt(msg.X); i >= 0 { // a click on the tab bar
			m.showTab(m.tabs[i])
		}
		return
	}
	if wheel != 0 {
		v.scroll(wheel, m.height)
		if v.atEnd(m.height) {
			v.newLines = 0
		}
		if v.dragging {
			v.selB = v.lineAt(max(msg.Y-1, 0))
		}
		return
	}
	line := v.lineAt(msg.Y - 1)
	switch msg.Action {
	case tea.MouseActionPress:
		if msg.Button != tea.MouseButtonLeft || msg.Y < 1 || v.loading || len(v.doc.Plain) == 0 {
			return
		}
		if msg.Shift && v.sel { // Shift+click extends the marking
			v.selB = line
			return
		}
		v.sel, v.selA, v.selB = true, line, line
		v.dragging, v.dragMoved = true, false
	case tea.MouseActionMotion:
		if !v.dragging {
			return
		}
		if msg.Y < 1 { // dragging above the text scrolls up
			v.scroll(-1, m.height)
		} else if msg.Y > v.bodyHeight(m.height) {
			v.scroll(1, m.height)
		}
		if line != v.selB {
			v.dragMoved = true
		}
		v.selB = line
	case tea.MouseActionRelease:
		if !v.dragging {
			return
		}
		v.dragging = false
		if !v.dragMoved {
			v.sel = false
			return
		}
		n := max(v.selA, v.selB) - min(v.selA, v.selB) + 1
		m.setStatus(fmt.Sprintf("%d line(s) marked, y or Ctrl+c copies", n))
	}
}

// editFromViewer opens the viewed file in the editor at the line on top.
func (m *Model) editFromViewer() tea.Cmd {
	v := m.viewer
	if v.fs == nil || v.live {
		m.setErr(fmt.Errorf("this view is not a file"))
		return nil
	}
	if v.size > editorMaxBytes {
		m.setErr(fmt.Errorf("%s has %s, e edits files up to 1 MB, p opens it in the editor program", v.name, humanSize(v.size)))
		return nil
	}
	// The tab stays shown until the editor has loaded, so an error leaves
	// you where you were. onEditorLoaded then hides it, leaveEditor returns.
	m.editorLine = v.y
	m.editTab = v
	m.setStatus("loading " + v.name + " …")
	return loadEditor(v.fs, v.path)
}

// copyPath puts the paths of the marked entries on the clipboard, one per
// line, without marks the path of the entry under the cursor, on ".." the
// path of the current directory. Local paths use \, server paths /, so they
// can be pasted into PowerShell or a server shell directly.
func (m *Model) copyPath() tea.Cmd {
	p := m.panes[m.active]
	path := p.cwd
	if ts := p.targets(); len(ts) > 1 {
		m.copyText(strings.Join(ts, "\n"))
		m.setStatus(fmt.Sprintf("copied %d paths, one per line", len(ts)))
		return nil
	} else if len(ts) == 1 {
		path = ts[0]
	}
	m.copyText(path)
	m.setStatus("copied " + path)
	return nil
}
