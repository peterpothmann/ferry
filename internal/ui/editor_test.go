package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeClipboard replaces the system clipboard for one test.
func fakeClipboard(m *Model) *string {
	var clip string
	m.clipWrite = func(s string) error { clip = s; return nil }
	m.clipRead = func() (string, error) { return clip, nil }
	return &clip
}

func TestEditorSavesServerFileAndDetectsConflicts(t *testing.T) {
	m, _ := setup(t)
	remote := demo.Home + "/project/run.sh"
	press(t, m, "tab")
	m.panes[1].rebuild("run.sh")
	press(t, m, "o", "e")
	if m.mode != modeEditor || m.editor.lines[0] != "#!/bin/bash" {
		t.Fatalf("mode %v status %q", m.mode, m.status)
	}
	typeText(t, m, "X")
	if !strings.Contains(m.View(), "[modified]") {
		t.Error("no modified marker")
	}
	press(t, m, "ctrl+z")
	if m.editor.lines[0] != "#!/bin/bash" || m.editor.dirty() {
		t.Fatalf("undo: %q dirty %v", m.editor.lines[0], m.editor.dirty())
	}
	press(t, m, "ctrl+y", "ctrl+s")
	if got := readRemote(t, m, remote); !strings.HasPrefix(got, "X#!/bin/bash\n#SBATCH") {
		t.Fatalf("server file after save: %q (status %q)", got, m.status)
	}
	if m.editor.dirty() || !strings.Contains(m.status, "saved") {
		t.Errorf("after save: dirty %v status %q", m.editor.dirty(), m.status)
	}

	// a job changes the file meanwhile: nothing is overwritten
	writeRemote(t, m, remote, "written by a job\n")
	typeText(t, m, "Y")
	press(t, m, "ctrl+s")
	if m.mode != modeMenu || !strings.Contains(m.menu.title, "was changed") {
		t.Fatalf("no conflict menu: mode %v status %q", m.mode, m.status)
	}
	if got := readRemote(t, m, remote); got != "written by a job\n" {
		t.Fatalf("overwritten without asking: %q", got)
	}
	press(t, m, "k") // keep the job's version, mine goes to a conflict copy
	if m.mode != modeEditor || m.editor.lines[0] != "written by a job" {
		t.Fatalf("editor after keep: mode %v status %q", m.mode, m.status)
	}
	es, _ := m.panes[1].fs.ReadDir(demo.Home + "/project")
	found := false
	for _, e := range es {
		if strings.HasPrefix(e.Name, "run.conflict-") {
			found = strings.HasPrefix(readRemote(t, m, demo.Home+"/project/"+e.Name), "XY#!/bin/bash")
		}
	}
	if !found {
		t.Error("conflict copy with my version missing")
	}
	press(t, m, "esc")
	if m.mode != modeViewer || m.editor != nil {
		t.Errorf("esc: mode %v", m.mode)
	}
}

func TestEditorKeepsLineEndingsAndCopies(t *testing.T) {
	m, local := setup(t)
	clip := fakeClipboard(m)
	p := filepath.Join(local, "win.txt")
	os.WriteFile(p, []byte("\uFEFFalpha\r\n\tbeta\r\n"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("win.txt")
	press(t, m, "o", "e")
	ed := m.editor
	if ed == nil || !ed.crlf || !ed.bom || !ed.tabs {
		t.Fatalf("editor %+v status %q", ed, m.status)
	}
	// mark the first line with Shift+↓, cut it, paste it at the end
	press(t, m, "shift+down", "ctrl+x")
	if *clip != "alpha\n" || ed.lines[0] != "\tbeta" {
		t.Fatalf("cut: clip %q lines %q", *clip, ed.lines)
	}
	press(t, m, "ctrl+end", "ctrl+v")
	typeText(t, m, "gamma")
	press(t, m, "ctrl+home", "end", "enter") // the new line keeps the tab
	typeText(t, m, "x")
	press(t, m, "ctrl+s")
	b, _ := os.ReadFile(p)
	if want := "\uFEFF\tbeta\r\n\tx\r\nalpha\r\ngamma"; string(b) != want {
		t.Errorf("saved %q, want %q", b, want)
	}

	// unsaved changes: Esc asks
	typeText(t, m, "!")
	press(t, m, "esc")
	if m.mode != modeMenu {
		t.Fatalf("no question for unsaved changes, mode %v", m.mode)
	}
	press(t, m, "esc") // keep editing
	if m.mode != modeEditor {
		t.Fatalf("mode %v", m.mode)
	}
	press(t, m, "esc", "d")
	if m.editor != nil {
		t.Error("discard did not close")
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "!") {
		t.Error("discarded change was saved")
	}
}

func TestEditorRefusesBinary(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "data.bin"), []byte{1, 0, 2}, 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("data.bin")
	press(t, m, "o", "e")
	if m.editor != nil || !m.statusErr {
		t.Errorf("binary opened: status %q", m.status)
	}
}

func TestViewerCopiesLines(t *testing.T) {
	m, _ := setup(t)
	clip := fakeClipboard(m)
	press(t, m, "tab")
	m.panes[1].rebuild("README.md")
	press(t, m, "o", "m") // m: the Markdown source
	v := m.viewer
	press(t, m, "shift+down", "shift+down", "shift+down") // lines 1–3
	press(t, m, "y")
	if *clip != "# Demo project\n\n- `run.sh` submits the job\n" {
		t.Errorf("marked lines: %q", *clip)
	}
	press(t, m, "y") // nothing marked: everything
	if !strings.HasSuffix(*clip, "holds measurements\n") || !strings.HasPrefix(*clip, "# Demo") {
		t.Errorf("all: %q", *clip)
	}

	// drag with the mouse over lines 2–4: the marking stays after the
	// release, y copies it
	*clip = ""
	mouse := func(a tea.MouseAction, y int) {
		m.Update(tea.MouseMsg{X: 10, Y: y, Button: tea.MouseButtonLeft, Action: a})
	}
	mouse(tea.MouseActionPress, 2)
	mouse(tea.MouseActionMotion, 3)
	mouse(tea.MouseActionMotion, 4)
	mouse(tea.MouseActionRelease, 4)
	if !v.sel || *clip != "" {
		t.Fatalf("after release: marked %v, clipboard %q", v.sel, *clip)
	}
	press(t, m, "y")
	if *clip != "\n- `run.sh` submits the job\n- `data/` holds measurements\n" {
		t.Errorf("drag: %q", *clip)
	}
	if v.sel {
		t.Error("marking stays after copying")
	}

	// E switches to the editor
	press(t, m, "e")
	if m.mode != modeEditor || m.editor.name != "README.md" {
		t.Fatalf("E from viewer: mode %v status %q", m.mode, m.status)
	}
}

// Holding Ctrl on Windows sends NUL "characters". They must not replace the
// marked text before Ctrl+c arrives.
func TestHoldingCtrlKeepsSelection(t *testing.T) {
	m, local := setup(t)
	clip := fakeClipboard(m)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("keep me"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("a.txt")
	press(t, m, "o", "e", "ctrl+a")
	for i := 0; i < 5; i++ { // Ctrl held down: key repeat
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{0}})
	}
	press(t, m, "ctrl+c")
	if *clip != "keep me" || m.editor.lines[0] != "keep me" || m.editor.dirty() {
		t.Errorf("clip %q line %q dirty %v", *clip, m.editor.lines[0], m.editor.dirty())
	}
}

func TestEscQuitsAfterAsking(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab", "j", "space") // mark an entry
	press(t, m, "esc")
	if n, _ := m.panes[1].selectionSize(); n != 0 || m.mode != modeNormal {
		t.Fatalf("first Esc: %d marked, mode %v", n, m.mode)
	}
	press(t, m, "esc")
	if m.mode != modeConfirm || !strings.Contains(m.confirmText, "Quit") {
		t.Fatalf("no question, mode %v", m.mode)
	}
	press(t, m, "esc") // no
	if m.mode != modeNormal {
		t.Fatalf("mode %v", m.mode)
	}
	press(t, m, "esc")
	_, cmd := m.Update(key("y"))
	if cmd == nil {
		t.Fatal("y did not quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("y did not quit")
	}
}

// Ctrl+f finds, Ctrl+Down/Up jump between matches and wrap around, Ctrl+b
// steps through the matches and replaces the chosen ones.
func TestEditorFindAndReplace(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("foo bar\nFoo baz\nqux foo\n"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("a.txt")
	press(t, m, "o", "e", "ctrl+f")
	typeText(t, m, "foo")
	press(t, m, "enter")
	ed := m.editor
	at := func(want string, row, col int) {
		t.Helper()
		if !ed.sel || ed.srow != row || ed.scol != col || ed.col != col+3 {
			t.Errorf("%s: selection at %d:%d (sel %v), want %d:%d", want, ed.srow, ed.scol, ed.sel, row, col)
		}
	}
	at("find", 0, 0)
	press(t, m, "ctrl+down")
	at("next", 1, 0)
	press(t, m, "ctrl+down")
	at("next", 2, 4)
	press(t, m, "ctrl+down")
	at("wrap forward", 0, 0)
	press(t, m, "ctrl+up")
	at("wrap back", 2, 4)
	press(t, m, "ctrl+up")
	at("previous", 1, 0)

	// Ctrl+b steps through the matches from the selected "Foo" on, which is
	// prefilled: replace it, skip the next, wrap around, replace the first.
	press(t, m, "ctrl+b")
	if got := m.input.Value(); got != "Foo" {
		t.Fatalf("prefilled %q", got)
	}
	press(t, m, "enter")
	typeText(t, m, "x")
	press(t, m, "enter")
	if ed.rep == nil {
		t.Fatalf("no replace session, status %q", m.status)
	}
	at("first", 1, 0)
	press(t, m, "y")
	at("second", 2, 4)
	press(t, m, "n")
	at("wrapped", 0, 0)
	press(t, m, "y")
	if ed.rep != nil || m.mode != modeEditor {
		t.Fatalf("session not finished: mode %v status %q", m.mode, m.status)
	}
	if got := strings.Join(ed.lines, "|"); !strings.HasPrefix(got, "x bar|x baz|qux foo") {
		t.Fatalf("after replace: %q", got)
	}
	if !strings.Contains(m.status, "2 replaced, 1 skipped") {
		t.Errorf("status %q", m.status)
	}
	press(t, m, "ctrl+z")
	if got := strings.Join(ed.lines, "|"); !strings.HasPrefix(got, "foo bar|x baz|qux foo") {
		t.Errorf("one undo step per replacement: %q", got)
	}

	// a replaces all remaining matches in one undo step, here the four "o"
	// in "foo bar" and "qux foo"
	press(t, m, "ctrl+home", "ctrl+b")
	m.input.SetValue("o")
	press(t, m, "enter")
	typeText(t, m, "0")
	press(t, m, "enter", "a")
	if got := strings.Join(ed.lines, "|"); !strings.HasPrefix(got, "f00 bar|x baz|qux f00") || ed.rep != nil {
		t.Fatalf("all: %q", got)
	}
	press(t, m, "ctrl+z")
	if got := strings.Join(ed.lines, "|"); !strings.HasPrefix(got, "foo bar|x baz|qux foo") {
		t.Errorf("undo all: %q", got)
	}
}

func TestViewerSearchKeys(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("foo\nbar\nfoo\nfoo\n"), 0o644)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("a.txt")
	press(t, m, "o", "ctrl+f")
	if m.mode != modeInput {
		t.Fatalf("Ctrl+f opens no search: mode %v", m.mode)
	}
	typeText(t, m, "foo")
	press(t, m, "enter")
	v := m.viewer
	for i, step := range []struct {
		key  string
		want int
	}{{"", 0}, {"ctrl+down", 2}, {"ctrl+down", 3}, {"ctrl+down", 0}, {"ctrl+up", 3}, {"down", 3}} {
		if step.key != "" {
			press(t, m, step.key)
		}
		if v.match != step.want {
			t.Errorf("step %d %s: match on line %d, want %d", i, step.key, v.match, step.want)
		}
	}
}
