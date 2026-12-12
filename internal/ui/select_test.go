package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func shiftKey(dir string) tea.KeyMsg {
	if dir == "up" {
		return tea.KeyMsg{Type: tea.KeyShiftUp}
	}
	return tea.KeyMsg{Type: tea.KeyShiftDown}
}

func marked(p *pane) []string {
	var out []string
	for _, e := range p.entries {
		if p.selected[e.Name] {
			out = append(out, e.Name)
		}
	}
	return out
}

func TestArrowsSwitchSidesBackspaceAndEnterChangeLevel(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "right")
	if m.active != 1 {
		t.Fatal("→ did not go to the right side")
	}
	press(t, m, "right") // already right: stays
	press(t, m, "j")     // data/
	press(t, m, "enter")
	if !strings.HasSuffix(m.panes[1].cwd, "/project/data") {
		t.Fatalf("Enter: cwd %q", m.panes[1].cwd)
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	drive(t, m, cmd)
	if !strings.HasSuffix(m.panes[1].cwd, "/project") || m.panes[1].currentName() != "data" {
		t.Fatalf("Backspace: cwd %q cursor %q", m.panes[1].cwd, m.panes[1].currentName())
	}
	press(t, m, "left")
	if m.active != 0 {
		t.Error("← did not go to the left side")
	}
}

func TestShiftSelectAndDeleteMany(t *testing.T) {
	m, local := setup(t)
	for _, n := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		os.WriteFile(filepath.Join(local, n), []byte(n), 0o644)
	}
	press(t, m, "ctrl+r")
	// cursor on "..", go to a.txt, then Shift+↓ twice → a, b, c
	press(t, m, "j")
	for i := 0; i < 2; i++ {
		_, cmd := m.Update(shiftKey("down"))
		drive(t, m, cmd)
	}
	if got := strings.Join(marked(m.panes[0]), ","); got != "a.txt,b.txt,c.txt" {
		t.Fatalf("marked %s", got)
	}
	press(t, m, "d")
	if m.mode != modeMenu || !strings.Contains(m.menu.title, "3 item(s)") {
		t.Fatalf("delete menu: mode %v", m.mode)
	}
	press(t, m, "y")
	left, _ := os.ReadDir(local)
	if len(left) != 1 || left[0].Name() != "d.txt" {
		t.Errorf("remaining: %v", left)
	}
}

func TestMouseCtrlShiftSelectAndMultiMenu(t *testing.T) {
	m, _ := setup(t)
	right := m.width/2 + 5
	rowOf := func(name string) int {
		for i, e := range m.panes[1].entries {
			if e.Name == name {
				return 2 + i - m.panes[1].offset
			}
		}
		t.Fatalf("%s not listed", name)
		return 0
	}
	press(t, m, "tab")
	m.Update(tea.MouseMsg{X: right, Y: rowOf("config.json"), Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m.Update(tea.MouseMsg{X: right, Y: rowOf("README.md"), Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, Shift: true})
	if got := strings.Join(marked(m.panes[1]), ","); got != "config.json,model.py,README.md" {
		t.Fatalf("Shift+click marked %s", got)
	}
	m.Update(tea.MouseMsg{X: right, Y: rowOf("model.py"), Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, Ctrl: true})
	if got := strings.Join(marked(m.panes[1]), ","); got != "config.json,README.md" {
		t.Fatalf("Ctrl+click: %s", got)
	}
	click(t, m, right, rowOf("README.md"), tea.MouseButtonRight)
	if m.mode != modeMenu || !strings.Contains(m.menu.title, "2 marked") {
		t.Fatalf("menu %+v", m.menu)
	}
	for _, it := range m.menu.items {
		if it.key == "e" || it.key == "o" {
			t.Errorf("open/edit offered for several files")
		}
	}
	press(t, m, "esc")
	// right click on an unmarked entry clears the marks
	click(t, m, right, rowOf("run.sh"), tea.MouseButtonRight)
	if n, _ := m.panes[1].selectionSize(); n != 0 || m.menu.title != "run.sh" {
		t.Errorf("marks %d, menu %q", n, m.menu.title)
	}
}
