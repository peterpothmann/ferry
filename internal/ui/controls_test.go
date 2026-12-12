package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

// Space marks the entry under the cursor and leaves the cursor there. Ins
// marks and goes to the next entry.
func TestSpaceMarksWithoutMoving(t *testing.T) {
	m, local := setup(t)
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		os.WriteFile(filepath.Join(local, n), []byte(n), 0o644)
	}
	press(t, m, "ctrl+r")
	p := m.panes[0]
	p.rebuild("a.txt")
	press(t, m, "space")
	if !p.selected["a.txt"] || p.currentName() != "a.txt" {
		t.Fatalf("Space: selected %v, cursor on %s", p.selected, p.currentName())
	}
	press(t, m, "space")
	if p.selected["a.txt"] {
		t.Errorf("second Space did not unmark a.txt")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyInsert})
	if !p.selected["a.txt"] || p.currentName() != "b.txt" {
		t.Errorf("Ins: selected %v, cursor on %s", p.selected, p.currentName())
	}
}

// y copies the path of the entry under the cursor, on ".." the directory,
// with marks every marked path, one per line.
func TestCopyPath(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "notes.txt"), nil, 0o644)
	var clip string
	m.clipWrite = func(s string) error { clip = s; return nil }
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("notes.txt")
	press(t, m, "y")
	if want := filepath.Join(local, "notes.txt"); clip != want {
		t.Errorf("y copied %q, want %q", clip, want)
	}
	m.panes[0].rebuild("..")
	press(t, m, "y")
	if clip != local {
		t.Errorf("y on .. copied %q, want %q", clip, local)
	}

	press(t, m, "tab") // server side: / paths
	m.panes[1].rebuild("run.sh")
	press(t, m, "y")
	if clip != demo.Home+"/project/run.sh" {
		t.Errorf("server y copied %q", clip)
	}

	m.panes[1].selected["run.sh"] = true
	m.panes[1].selected["model.py"] = true
	press(t, m, "y")
	got := strings.Split(clip, "\n")
	if len(got) != 2 || !slices.Contains(got, demo.Home+"/project/run.sh") || !slices.Contains(got, demo.Home+"/project/model.py") {
		t.Errorf("y with marks copied %q", clip)
	}
}

// o on an image opens it in its app, the viewer cannot show it. SVG is text
// and opens as a tab, e there edits it. In the panes e does nothing.
func TestEditImageOpensApp(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "plot.png"), []byte("\x89PNG\r\n"), 0o644)
	os.WriteFile(filepath.Join(local, "icon.svg"), []byte("<svg/>\n"), 0o644)
	var opened []string
	m.openDefault = func(p string) error { opened = append(opened, filepath.Base(p)); return nil }
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("plot.png")
	press(t, m, "o")
	if len(opened) != 1 || opened[0] != "plot.png" || m.mode != modeNormal {
		t.Fatalf("o on png: opened %v, mode %v", opened, m.mode)
	}
	m.panes[0].rebuild("icon.svg")
	press(t, m, "e")
	if m.mode != modeNormal || m.editor != nil {
		t.Fatalf("e in the panes: mode %v", m.mode)
	}
	press(t, m, "o")
	if m.mode != modeViewer || len(opened) != 1 {
		t.Fatalf("o on svg: mode %v, opened %v", m.mode, opened)
	}
	press(t, m, "e")
	if m.mode != modeEditor {
		t.Errorf("e in the viewer: mode %v", m.mode)
	}
}
