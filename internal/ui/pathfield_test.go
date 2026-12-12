package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

func ctrl(t tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: t} }

func update(t *testing.T, m *Model, msg tea.Msg) {
	t.Helper()
	_, cmd := m.Update(msg)
	drive(t, m, cmd)
}

// g edits the path in the title line, the pane follows while typing, Tab
// takes the name under the cursor, Enter on a file goes to its directory.
func TestPathFieldFollowsTyping(t *testing.T) {
	m, _ := setup(t)
	project := demo.Home + "/project"
	press(t, m, "tab", "g")
	p := m.panes[1]
	if m.mode != modePath || m.input.Value() != project+"/" {
		t.Fatalf("g: mode %v, field %q", m.mode, m.input.Value())
	}
	if v := m.View(); !strings.Contains(v, project+"/") || !strings.Contains(v, "Explorer") {
		t.Errorf("field not in the title line:\n%s", v)
	}
	typeText(t, m, "da")
	if p.cwd != project || p.currentName() != "data" {
		t.Fatalf("da: cwd %q, cursor %q", p.cwd, p.currentName())
	}
	press(t, m, "tab")
	if m.input.Value() != project+"/data/" || p.cwd != project+"/data" {
		t.Fatalf("Tab: field %q, cwd %q", m.input.Value(), p.cwd)
	}
	typeText(t, m, "MEAS") // case does not matter
	if p.currentName() != "measurements.csv" {
		t.Fatalf("MEAS: cursor %q", p.currentName())
	}
	typeText(t, m, "x")
	if !m.path.noMatch || !strings.Contains(m.View(), "no name starts with") {
		t.Errorf("no match not shown: %+v", m.path)
	}
	press(t, m, "backspace")
	press(t, m, "tab", "enter")
	if m.mode != modeNormal || p.cwd != project+"/data" || p.currentName() != "measurements.csv" {
		t.Fatalf("Enter on a file: mode %v, cwd %q, cursor %q", m.mode, p.cwd, p.currentName())
	}
	if m.input.Prompt != "> " {
		t.Errorf("prompt of the other inputs not given back: %q", m.input.Prompt)
	}
}

// Esc gives the pane back its directory, cursor and marks. A path that does
// not exist keeps the field open with an error.
func TestPathFieldEscAndMissing(t *testing.T) {
	m, _ := setup(t)
	project := demo.Home + "/project"
	press(t, m, "tab")
	p := m.panes[1]
	for p.currentName() != "run.sh" {
		p.move(1)
	}
	press(t, m, "space")
	cursor := p.cursor
	press(t, m, "g")
	for range len(project) {
		press(t, m, "backspace")
	}
	typeText(t, m, "/ho")
	if p.cwd != "/" || p.currentName() != "home" {
		t.Fatalf("/ho: cwd %q, cursor %q", p.cwd, p.currentName())
	}
	press(t, m, "esc")
	if m.mode != modeNormal || p.cwd != project || p.cursor != cursor || !p.selected["run.sh"] {
		t.Fatalf("Esc: mode %v, cwd %q, cursor %d (want %d), marks %v", m.mode, p.cwd, p.cursor, cursor, p.selected)
	}

	press(t, m, "g")
	typeText(t, m, "nothing/here")
	if m.path.miss == nil {
		t.Errorf("missing directory not reported")
	}
	press(t, m, "enter")
	if m.mode != modePath || !strings.Contains(m.View(), "does not exist") {
		t.Fatalf("Enter on a missing path: mode %v\n%s", m.mode, m.View())
	}
	press(t, m, "esc")
	if p.cwd != project {
		t.Errorf("cwd after Esc %q", p.cwd)
	}
}

// Ctrl+c copies the typed path, Ctrl+o opens it in Explorer, a file
// selected. On the server Ctrl+o says why it cannot.
func TestPathFieldCopyAndExplorer(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "notes.txt"), []byte("x"), 0o644)
	var copied string
	m.clipWrite = func(s string) error { copied = s; return nil }
	var dir, file string
	m.explore = func(d, f string) error { dir, file = d, f; return nil }

	press(t, m, "g")
	typeText(t, m, "notes.txt")
	update(t, m, ctrl(tea.KeyCtrlC))
	if want := filepath.Join(local, "notes.txt"); copied != want {
		t.Errorf("Ctrl+c copied %q, want %q", copied, want)
	}
	update(t, m, ctrl(tea.KeyCtrlO))
	if dir != local || file != "notes.txt" || m.statusErr {
		t.Errorf("Ctrl+o: %q %q, status %q", dir, file, m.status)
	}
	press(t, m, "esc", "tab", "g")
	update(t, m, ctrl(tea.KeyCtrlO))
	if !m.statusErr || !strings.Contains(m.status, "only opens paths on this computer") {
		t.Errorf("Ctrl+o on the server: %q", m.status)
	}
}

// A pasted path opens the field on the side it belongs to and Enter goes
// there.
func TestPastedPathGoesToItsSide(t *testing.T) {
	m, local := setup(t)
	os.Mkdir(filepath.Join(local, "sub"), 0o755)
	paste := func(s string) {
		t.Helper()
		update(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true})
	}
	paste(demo.Home + "/project/data/Data.csv\n") // the local side is active
	if m.mode != modePath || m.path.pane != 1 || m.active != 1 {
		t.Fatalf("server path: mode %v, path %+v, active %d", m.mode, m.path, m.active)
	}
	press(t, m, "enter")
	if p := m.panes[1]; p.cwd != demo.Home+"/project/data" || p.currentName() != "Data.csv" {
		t.Fatalf("server path: cwd %q, cursor %q", p.cwd, p.currentName())
	}
	if filepath.VolumeName(local) != "" { // a Windows path from Explorer, with quotes
		paste(`"` + filepath.Join(local, "sub") + `"`)
		if m.mode != modePath || m.path.pane != 0 {
			t.Fatalf("local path: mode %v, path %+v", m.mode, m.path)
		}
		press(t, m, "enter")
		if m.panes[0].cwd != filepath.Join(local, "sub") {
			t.Errorf("local path: cwd %q", m.panes[0].cwd)
		}
	}
}
