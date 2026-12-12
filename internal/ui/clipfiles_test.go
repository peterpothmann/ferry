package ui

import (
	"os"
	"path/filepath"
	"testing"

	"ferry/internal/demo"
	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// Ctrl+c on the local side, Ctrl+v on the server copies the file there.
// Ctrl+c no longer quits.
func TestClipboardCopyToOtherSide(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "notes.txt"), []byte("hello"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("notes.txt")
	_, cmd := m.Update(key("ctrl+c"))
	if cmd != nil {
		drive(t, m, cmd)
	}
	if m.fclip == nil {
		t.Fatal("Ctrl+c did not take the file")
	}
	press(t, m, "tab", "ctrl+v")
	if got := readRemote(t, m, demo.Home+"/project/notes.txt"); got != "hello" {
		t.Errorf("server copy = %q", got)
	}
	if _, err := os.Stat(filepath.Join(local, "notes.txt")); err != nil {
		t.Errorf("the source must stay after a copy: %v", err)
	}
}

// Pasting into the same directory creates duplicates instead of
// overwriting.
func TestClipboardDuplicateInSameDir(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("A"), 0o644)
	os.Mkdir(filepath.Join(local, "dir"), 0o755)
	os.WriteFile(filepath.Join(local, "dir", "x"), []byte("X"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("a.txt")
	press(t, m, "ctrl+c", "ctrl+v", "ctrl+v")
	for _, n := range []string{"a copy.txt", "a copy 2.txt"} {
		if b, err := os.ReadFile(filepath.Join(local, n)); err != nil || string(b) != "A" {
			t.Errorf("%s: %q %v", n, b, err)
		}
	}
	m.panes[0].rebuild("dir")
	press(t, m, "ctrl+c", "ctrl+v")
	if b, err := os.ReadFile(filepath.Join(local, "dir copy", "x")); err != nil || string(b) != "X" {
		t.Errorf("dir copy/x: %q %v", b, err)
	}
	// a cut cannot be pasted where it already is
	press(t, m, "ctrl+x", "ctrl+v")
	if !m.statusErr {
		t.Errorf("cut pasted into its own directory: %q", m.status)
	}
}

// Ctrl+x and Ctrl+v on the same side rename, the source is gone. A
// directory cannot go into itself.
func TestClipboardCutOnServer(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab")
	m.panes[1].rebuild("README.md")
	press(t, m, "ctrl+x")
	m.panes[1].rebuild("data")
	press(t, m, "enter", "ctrl+v")
	if got := readRemote(t, m, demo.Home+"/project/data/README.md"); got == "" {
		t.Errorf("README.md not moved into data")
	}
	if _, err := m.panes[1].fs.Stat(demo.Home + "/project/README.md"); err == nil {
		t.Errorf("README.md still in project")
	}
	if m.fclip != nil {
		t.Errorf("the cut stays on the clipboard after the move")
	}

	press(t, m, "backspace")
	m.panes[1].rebuild("data")
	press(t, m, "ctrl+x", "enter", "ctrl+v")
	if !m.statusErr {
		t.Errorf("data pasted into itself: %q", m.status)
	}
}

// Windows Terminal sends Ctrl+v as a paste event. With files on the
// clipboard it pastes them, without it the text goes into the path field.
func TestClipboardPasteEvent(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("A"), 0o644)
	press(t, m, "ctrl+r")
	paste := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("whatever"), Paste: true}
	_, cmd := m.Update(paste)
	drive(t, m, cmd)
	if m.mode != modePath || m.input.Value() != "whatever" {
		t.Errorf("paste without files: mode %v, field %q", m.mode, m.input.Value())
	}
	press(t, m, "esc")
	m.panes[0].rebuild("a.txt")
	press(t, m, "ctrl+c")
	_, cmd = m.Update(paste)
	drive(t, m, cmd)
	if _, err := os.Stat(filepath.Join(local, "a copy.txt")); err != nil {
		t.Errorf("paste event did not paste the file: %v", err)
	}
}

func TestDuplicateName(t *testing.T) {
	f := fsys.NewLocal()
	used := map[string]bool{foldName(f, "report copy.txt"): true}
	for _, c := range []struct {
		name string
		dir  bool
		want string
	}{
		{"report.txt", false, "report copy 2.txt"},
		{".bashrc", false, ".bashrc copy"},
		{"Makefile", false, "Makefile copy"},
		{"v1.2", true, "v1.2 copy"},
	} {
		if got := duplicateName(f, used, c.name, c.dir); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Ctrl+v in Windows Terminal pastes the marker Ctrl+c put on the clipboard.
// It arrives as one key and pastes the files.
func TestClipboardMarker(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("A"), 0o644)
	var clip string
	m.clipWrite = func(s string) error { clip = s; return nil }
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("a.txt")
	press(t, m, "ctrl+c")
	if clip != string(clipMarker) {
		t.Fatalf("clipboard %q, want the marker", clip)
	}
	press(t, m, clip)
	if _, err := os.Stat(filepath.Join(local, "a copy.txt")); err != nil {
		t.Errorf("marker did not paste: %v", err)
	}
}
