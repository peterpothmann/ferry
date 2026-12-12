package ui

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

func openSlurmLog(t *testing.T, m *Model) *viewer {
	t.Helper()
	press(t, m, "tab")
	for m.panes[1].currentName() != "slurm-4711.out" {
		press(t, m, "j")
	}
	press(t, m, "o")
	if m.viewer == nil || m.viewer.loading {
		t.Fatal("viewer did not load")
	}
	return m.viewer
}

func TestViewerSearchFindsAllMatches(t *testing.T) {
	m, _ := setup(t)
	v := openSlurmLog(t, m)

	press(t, m, "enter") // no search yet: Enter must not scroll
	if v.y != 0 {
		t.Fatalf("Enter scrolled to %d", v.y)
	}
	press(t, m, "/")
	typeText(t, m, "STEP 01") // case-insensitive
	press(t, m, "enter")
	if len(v.matches) != 10 { // [step 010] … [step 019]
		t.Fatalf("matches = %v", v.matches)
	}
	if v.match != 9 {
		t.Errorf("first match on line %d, want 9", v.match)
	}
	if view := m.View(); !strings.Contains(view, "1/10") {
		t.Errorf("counter missing:\n%s", view)
	}
	press(t, m, "enter", "enter")
	if v.match != 11 {
		t.Errorf("after 2× Enter on line %d, want 11", v.match)
	}
	press(t, m, "N")
	if v.match != 10 {
		t.Errorf("after N on line %d, want 10", v.match)
	}
	press(t, m, "esc")
	if m.viewer != nil {
		t.Error("Esc did not close the viewer")
	}
}

func TestViewerEndAndHomeInSmallFiles(t *testing.T) {
	m, _ := setup(t)
	v := openSlurmLog(t, m)
	press(t, m, "end")
	if v.y == 0 || v.y != v.maxY(m.height) {
		t.Fatalf("End: y = %d, max %d", v.y, v.maxY(m.height))
	}
	press(t, m, "home")
	if v.y != 0 {
		t.Errorf("Home: y = %d", v.y)
	}
}

// Pasted text never runs as keys ("dq" would delete and quit), it goes into
// the path field, and a paste of several lines is ignored.
func TestPasteIsIgnored(t *testing.T) {
	m, _ := setup(t)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("dq"), Paste: true})
	drive(t, m, cmd)
	if m.mode != modePath || m.input.Value() != "dq" {
		t.Errorf("paste: mode %v, field %q", m.mode, m.input.Value())
	}
	press(t, m, "esc")
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d\nq"), Paste: true})
	if cmd != nil || m.mode != modeNormal || !m.statusErr {
		t.Errorf("paste of two lines was not ignored: mode %v status %q", m.mode, m.status)
	}
}

func click(t *testing.T, m *Model, x, y int, b tea.MouseButton) {
	t.Helper()
	_, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionPress})
	drive(t, m, cmd)
}

func TestMouse(t *testing.T) {
	m, _ := setup(t)
	right := m.width/2 + 5
	// remote pane rows: y=2 "..", y=3 data/, …
	click(t, m, right, 3, tea.MouseButtonLeft)
	if m.active != 1 || m.panes[1].currentName() != "data" {
		t.Fatalf("click: active %d cursor %q", m.active, m.panes[1].currentName())
	}
	click(t, m, right, 3, tea.MouseButtonLeft) // double click opens
	if !strings.HasSuffix(m.panes[1].cwd, "/data") {
		t.Fatalf("double click: cwd %q", m.panes[1].cwd)
	}
	click(t, m, right, 2, tea.MouseButtonLeft) // ".." twice = up
	click(t, m, right, 2, tea.MouseButtonLeft)

	// right click on a file opens the context menu, "v" views it
	row := -1
	for i, e := range m.panes[1].entries {
		if e.Name == "run.sh" {
			row = i
		}
	}
	click(t, m, right, 2+row, tea.MouseButtonRight)
	if m.mode != modeMenu || m.menu.title != "run.sh" {
		t.Fatalf("right click: mode %v menu %+v", m.mode, m.menu)
	}
	press(t, m, "o")
	if m.viewer == nil || m.viewer.name != "run.sh" {
		t.Fatalf("menu item did not open the viewer")
	}
	press(t, m, "esc")

	// wheel scrolls without changing the active side
	m.active = 0
	click(t, m, right, 5, tea.MouseButtonWheelDown)
	if m.active != 0 || m.panes[1].cursor == 0 {
		t.Errorf("wheel: active %d cursor %d", m.active, m.panes[1].cursor)
	}
}

func readRemote(t *testing.T, m *Model, p string) string {
	t.Helper()
	f, err := m.panes[1].fs.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	return string(b)
}

func writeRemote(t *testing.T, m *Model, p, content string) {
	t.Helper()
	w, err := m.panes[1].fs.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, content)
	w.Close()
}

func tickEdits(t *testing.T, m *Model) {
	t.Helper()
	for i := 0; i < 2; i++ { // first tick sees the change, second uploads
		_, cmd := m.Update(editTickMsg{})
		drive(t, m, cmd)
	}
}

func TestEditRemoteFileUploadsOnSave(t *testing.T) {
	m, _ := setup(t)
	var launched []string
	m.launch = func(c *exec.Cmd, _ bool) tea.Cmd {
		launched = append(launched, c.Args[len(c.Args)-1])
		return nil
	}
	remote := demo.Home + "/project/run.sh"
	press(t, m, "tab")
	for m.panes[1].currentName() != "run.sh" {
		press(t, m, "j")
	}
	press(t, m, "p")
	if len(launched) != 1 || len(m.edits) != 1 {
		t.Fatalf("launched %v, sessions %d, status %q", launched, len(m.edits), m.status)
	}
	copyPath := launched[0]
	if b, _ := os.ReadFile(copyPath); !strings.Contains(string(b), "SBATCH") {
		t.Fatalf("temporary copy = %q", b)
	}

	// save in the editor → uploaded, old version backed up
	os.WriteFile(copyPath, []byte("#!/bin/bash\necho edited\n"), 0o644)
	tickEdits(t, m)
	if got := readRemote(t, m, remote); got != "#!/bin/bash\necho edited\n" {
		t.Fatalf("server file = %q (status %q)", got, m.status)
	}
	if backups, _ := filepath.Glob(filepath.Join(m.cfg.BackupRoot(), "*", "server", "run.sh")); len(backups) != 1 {
		t.Errorf("backups = %v", backups)
	}

	// a job changes the server file, then the user saves again → ask
	writeRemote(t, m, remote, "written by a job\n")
	os.WriteFile(copyPath, []byte("#!/bin/bash\necho second edit\n"), 0o644)
	tickEdits(t, m)
	if m.mode != modeMenu {
		t.Fatalf("no conflict question, mode %v, server %q", m.mode, readRemote(t, m, remote))
	}
	if readRemote(t, m, remote) != "written by a job\n" {
		t.Fatal("server file was overwritten without asking")
	}

	// keep the server version, my version goes next to it
	press(t, m, "k")
	if readRemote(t, m, remote) != "written by a job\n" {
		t.Error("server version not kept")
	}
	copies, _ := m.panes[1].fs.ReadDir(demo.Home + "/project")
	found := false
	for _, e := range copies {
		if strings.HasPrefix(e.Name, "run.conflict-") {
			found = readRemote(t, m, demo.Home+"/project/"+e.Name) == "#!/bin/bash\necho second edit\n"
		}
	}
	if !found {
		t.Error("conflict copy with my version missing")
	}
	if b, _ := os.ReadFile(copyPath); string(b) != "written by a job\n" {
		t.Errorf("temporary copy not refreshed: %q", b)
	}

	// next conflict: overwrite
	writeRemote(t, m, remote, "job again\n")
	os.WriteFile(copyPath, []byte("mine wins\n"), 0o644)
	tickEdits(t, m)
	press(t, m, "o")
	if got := readRemote(t, m, remote); got != "mine wins\n" {
		t.Errorf("overwrite: server = %q", got)
	}
}

// p picks the program by type: text and scripts go to the editor, images
// and binary files to their app. Scripts never run.
func TestOpenPicksProgramByType(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "job.sh"), []byte("rm -rf /"), 0o644)
	os.WriteFile(filepath.Join(local, "notes.txt"), []byte("text"), 0o644)
	os.WriteFile(filepath.Join(local, "plot.png"), []byte("\x89PNG\r\n"), 0o644)
	os.WriteFile(filepath.Join(local, "data.nc"), []byte("CDF\x01\x00\x00"), 0o644)
	var opened, edited []string
	m.openDefault = func(p string) error { opened = append(opened, filepath.Base(p)); return nil }
	m.launch = func(c *exec.Cmd, _ bool) tea.Cmd {
		edited = append(edited, filepath.Base(c.Args[len(c.Args)-1]))
		return nil
	}
	press(t, m, "ctrl+r")
	for _, name := range []string{"job.sh", "notes.txt", "plot.png", "data.nc"} {
		m.panes[0].rebuild(name)
		if m.panes[0].currentName() != name {
			t.Fatalf("%s not in the listing", name)
		}
		press(t, m, "p")
	}
	if got := strings.Join(edited, ","); got != "job.sh,notes.txt" {
		t.Errorf("edited %s", got)
	}
	if got := strings.Join(opened, ","); got != "plot.png,data.nc" {
		t.Errorf("opened %s", got)
	}

	// a server image is downloaded and opened in its app
	press(t, m, "tab")
	writeRemote(t, m, demo.Home+"/project/fig.png", "\x89PNG\r\n")
	press(t, m, "ctrl+r")
	m.panes[1].rebuild("fig.png")
	press(t, m, "p")
	if len(opened) != 3 || opened[2] != "fig.png" {
		t.Errorf("server image: opened %v", opened)
	}
}
