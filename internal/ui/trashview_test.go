package ui

import (
	"strings"
	"testing"

	"ferry/internal/demo"
)

// trashFile deletes name in the remote project into the trash.
func trashFile(t *testing.T, m *Model, name string) {
	t.Helper()
	m.active = 1
	for m.panes[1].currentName() != name {
		before := m.panes[1].cursor
		press(t, m, "j")
		if m.panes[1].cursor == before {
			press(t, m, "home")
		}
	}
	press(t, m, "d", "y")
	if !strings.Contains(m.status, "moved to the trash") {
		t.Fatalf("delete %s: %q", name, m.status)
	}
}

func trashNames(v *trashView) []string {
	var out []string
	for _, e := range v.entries {
		out = append(out, e.name)
	}
	return out
}

func TestTrashViewRestoreAskAndPurge(t *testing.T) {
	m, _ := setup(t)
	f := m.panes[1].fs
	project := demo.Home + "/project"
	trashFile(t, m, "run.sh")
	trashFile(t, m, "README.md")
	trashFile(t, m, "model.py")
	m.lastTrash = nil // as after a restart

	press(t, m, "ctrl+d")
	v := m.trashv
	if m.mode != modeTrash || v == nil || len(v.entries) != 3 {
		t.Fatalf("Z: mode %v, entries %v", m.mode, trashNames(v))
	}
	if v.entries[0].orig != project+"/"+v.entries[0].name {
		t.Errorf("original path %q", v.entries[0].orig)
	}
	if !strings.Contains(m.View(), "← "+project) {
		t.Errorf("the list does not show where entries came from:\n%s", m.View())
	}

	// r brings run.sh back
	for v.entries[v.cursor].name != "run.sh" {
		press(t, m, "j")
	}
	press(t, m, "enter")
	if _, err := f.Lstat(project + "/run.sh"); err != nil {
		t.Fatalf("run.sh not back: %v (status %q)", err, m.status)
	}
	if v = m.trashv; len(v.entries) != 2 {
		t.Fatalf("after r: %v", trashNames(v))
	}

	// README.md's place is taken again: ferry asks, n puts it next to it
	w, _ := f.Create(project + "/README.md")
	w.Write([]byte("new"))
	w.Close()
	v.cursor = 0
	for v.entries[v.cursor].name != "README.md" {
		press(t, m, "j")
	}
	press(t, m, "enter")
	if m.mode != modeMenu || !strings.Contains(m.menu.title, "taken") {
		t.Fatalf("no question for the taken place: mode %v", m.mode)
	}
	press(t, m, "n")
	if _, err := f.Lstat(project + "/README (2).md"); err != nil {
		t.Fatalf("not put next to it: %v (status %q)", err, m.status)
	}
	if m.mode != modeTrash {
		t.Fatalf("back in the trash view? mode %v", m.mode)
	}

	// d deletes model.py permanently, then the trash is empty
	press(t, m, "d")
	if m.mode != modeConfirm {
		t.Fatalf("d: mode %v", m.mode)
	}
	press(t, m, "y")
	if len(m.trashv.entries) != 0 || !strings.Contains(m.View(), "the trash is empty") {
		t.Fatalf("after d: %v\n%s", trashNames(m.trashv), m.View())
	}
	home, _ := f.Home()
	if es, _ := f.ReadDir(f.Join(home, trashName)); len(es) != 0 {
		t.Errorf("empty delete directories stay: %v", es)
	}
	press(t, m, "esc")
	if m.mode != modeNormal {
		t.Errorf("Esc: mode %v", m.mode)
	}
}

func TestTrashViewMarksAWholeDelete(t *testing.T) {
	m, _ := setup(t)
	p := m.panes[1]
	p.selected["run.sh"], p.selected["README.md"] = true, true
	m.active = 1
	press(t, m, "d", "y") // one delete with two entries
	trashFile(t, m, "model.py")

	press(t, m, "ctrl+d")
	v := m.trashv
	for v.entries[v.cursor].name != "run.sh" {
		press(t, m, "j")
	}
	press(t, m, "a")
	var marked []string
	for i, e := range v.entries {
		if v.marked[i] {
			marked = append(marked, e.name)
		}
	}
	if strings.Join(marked, ",") != "README.md,run.sh" {
		t.Fatalf("a marked %v", marked)
	}
	press(t, m, "a")
	if len(v.marked) != 0 {
		t.Fatalf("second a left %d marked", len(v.marked))
	}
}
