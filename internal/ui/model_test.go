package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/fsys"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
)

// drive runs commands and feeds their messages back into the model, like the
// bubbletea runtime does, until nothing is left.
func drive(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	deadline := time.Now().Add(10 * time.Second)
	for len(queue) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("drive: timeout")
		}
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case nil, tea.QuitMsg:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		default:
			_, next := m.Update(msg)
			queue = append(queue, next)
		}
	}
}

func key(s string) tea.KeyMsg {
	switch s {
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "space":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func press(t *testing.T, m *Model, keys ...string) {
	t.Helper()
	for _, k := range keys {
		_, cmd := m.Update(key(k))
		drive(t, m, cmd)
	}
}

func typeText(t *testing.T, m *Model, s string) {
	t.Helper()
	for _, r := range s {
		press(t, m, string(r))
	}
}

func setup(t *testing.T) (*Model, string) {
	t.Helper()
	return setupWith(t, nil)
}

// setupWith lets a test change the config and options before Init.
func setupWith(t *testing.T, prepare func(cfg *config.Config, o *Options)) (*Model, string) {
	t.Helper()
	c, err := demo.Client(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	local := t.TempDir()
	cfg, err := config.LoadFile(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.BackupDir = filepath.Join(t.TempDir(), "backup")
	o := Options{Config: cfg, Host: "demo", Local: fsys.NewLocal(), Remote: fsys.NewRemote(c, "demo"),
		LocalDir: local, RemoteDir: demo.Home + "/project",
		Runners: [2]shell.Runner{shell.NewLocal(nil), nil}}
	if prepare != nil {
		prepare(cfg, &o)
	}
	m := New(o)
	t.Cleanup(m.Close)
	m.autoTick = func() tea.Cmd { return nil }
	m.refreshTick = func() tea.Cmd { return nil } // tests send refreshTickMsg themselves
	// no real timers, editors or apps in tests
	m.tick = func() tea.Cmd { return nil }
	m.viewTick = func() tea.Cmd { return nil } // tests send viewTickMsg themselves
	m.jobsTick = func(*jobsView) tea.Cmd { return nil }
	m.launch = func(*exec.Cmd, bool) tea.Cmd { return nil }
	// never the real recycle bin: "recycled" files go to a temp directory
	binDir := t.TempDir()
	m.canRecycle = func(string) bool { return true }
	m.recycle = func(paths []string) error {
		for _, p := range paths {
			if err := os.Rename(p, filepath.Join(binDir, filepath.Base(p))); err != nil {
				return err
			}
		}
		return nil
	}
	m.openDefault = func(string) error { return nil }
	m.clipWrite = func(string) error { return nil } // never touch the real clipboard
	m.clipRead = func() (string, error) { return "", nil }
	m.keyWindow = 0 // keys run at once, TestPasteGuard covers the guard
	m.editDir = t.TempDir()
	m.editDebounce = 0
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	drive(t, m, m.Init())
	return m, local
}

func TestCopyRemoteSelectionToLocal(t *testing.T) {
	m, local := setup(t)
	if v := m.View(); !strings.Contains(v, "run.sh") || !strings.Contains(v, "data/") {
		t.Fatalf("remote listing not shown:\n%s", v)
	}
	press(t, m, "tab") // remote pane
	press(t, m, "+")
	typeText(t, m, "*.sh")
	press(t, m, "enter")
	if n, _ := m.panes[1].selectionSize(); n != 1 {
		t.Fatalf("selected %d, want 1", n)
	}
	press(t, m, "c")
	if m.mode != modeNormal {
		t.Fatalf("mode = %v after copy, status %q", m.mode, m.status)
	}
	if _, err := os.Stat(filepath.Join(local, "run.sh")); err != nil {
		t.Fatalf("not copied: %v (status %q)", err, m.status)
	}
	if !strings.Contains(m.status, "1 file") {
		t.Errorf("status = %q", m.status)
	}
}

func TestBookmarkPairAndMirror(t *testing.T) {
	m, local := setup(t)
	if err := os.MkdirAll(filepath.Join(local, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	press(t, m, "ctrl+r")
	press(t, m, "b", "enter") // the last line of the list saves a bookmark
	press(t, m, "enter")      // default name
	press(t, m, "1", "enter")
	if len(m.cfg.Bookmarks) != 1 || m.cfg.Bookmarks[0].Key != "1" {
		t.Fatalf("bookmarks = %+v (status %q)", m.cfg.Bookmarks, m.status)
	}
	// enter local "data", then "=" opens remote project/data
	for m.panes[0].currentName() != "data" {
		press(t, m, "j")
	}
	press(t, m, "enter")
	press(t, m, "=")
	if got := m.panes[1].cwd; got != demo.Home+"/project/data" {
		t.Fatalf("remote cwd = %q, status %q", got, m.status)
	}
	// a bookmark moves only the active side, "=" brings the other one along
	press(t, m, "tab", "1")
	if m.panes[0].cwd != local || m.panes[1].cwd != demo.Home+"/project/data" {
		t.Errorf("after jump: %q / %q", m.panes[0].cwd, m.panes[1].cwd)
	}
	press(t, m, "=")
	if m.panes[1].cwd != demo.Home+"/project" || m.active != 1 {
		t.Errorf("after =: %q, active %d", m.panes[1].cwd, m.active)
	}
	// on the server side the same key moves only the server side
	drive(t, m, m.load(0, filepath.Join(local, "data"), ""))
	drive(t, m, m.load(1, demo.Home+"/project/data", ""))
	m.active = 1
	press(t, m, "1")
	if m.panes[1].cwd != demo.Home+"/project" || m.panes[0].cwd != filepath.Join(local, "data") {
		t.Errorf("remote jump: %q / %q", m.panes[0].cwd, m.panes[1].cwd)
	}
}

// A bookmark with only one side moves that side, whichever side is active.
func TestOneSidedBookmark(t *testing.T) {
	m, _ := setup(t)
	m.cfg.Bookmarks = []config.Bookmark{{Name: "data", Key: "2", Remote: demo.Home + "/project/data"}}
	press(t, m, "2") // the local side is active
	if m.active != 1 || m.panes[1].cwd != demo.Home+"/project/data" {
		t.Errorf("active %d remote %q", m.active, m.panes[1].cwd)
	}
}

func TestViewerRendersCSVTable(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab")
	press(t, m, "g")
	m.input.SetValue("data")
	press(t, m, "enter")
	for m.panes[1].currentName() != "measurements.csv" {
		press(t, m, "j")
	}
	press(t, m, "o")
	if m.viewer == nil || m.viewer.doc.Kind != "CSV table" {
		t.Fatalf("viewer = %+v", m.viewer)
	}
	if v := m.View(); !strings.Contains(v, "Bombus terrestris") || !strings.Contains(v, "│") {
		t.Errorf("table not rendered:\n%s", v)
	}
	press(t, m, "esc")
	if m.viewer != nil || m.mode != modeNormal {
		t.Error("viewer did not close")
	}
}
