package ui

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// viewIn opens the file name of pane i in the viewer.
func viewIn(t *testing.T, m *Model, i int, name string) *viewer {
	t.Helper()
	m.active = i
	drive(t, m, m.reload(i))
	p := m.panes[i]
	p.cursor = 0
	for p.currentName() != name {
		if p.cursor == len(p.entries)-1 {
			t.Fatalf("%s not in pane %d", name, i)
		}
		p.move(1)
	}
	press(t, m, "o")
	if m.viewer == nil || m.viewer.loading || m.viewer.err != nil {
		t.Fatalf("viewer: %+v", m.viewer)
	}
	return m.viewer
}

// poll runs one check of every followed tab, as the timer would.
func poll(t *testing.T, m *Model) {
	t.Helper()
	for _, v := range m.tabs {
		v.lastPoll = time.Time{}
	}
	drive(t, m, func() tea.Msg { return viewTickMsg{} })
}

func plainText(v *viewer) string { return strings.Join(v.doc.Plain, "|") }

func TestFollowAppendsAndReplacesPartialLine(t *testing.T) {
	m, local := setup(t)
	path := filepath.Join(local, "run.log")
	writeFile(t, path, "one\ntwo\n")
	v := viewIn(t, m, 0, "run.log")
	if !v.follow || !strings.Contains(m.View(), "live") {
		t.Fatalf("not following:\n%s", m.View())
	}

	appendFile(t, path, "three\nfou")
	poll(t, m)
	if got := plainText(v); got != "one|two|three|fou" || !v.partial {
		t.Fatalf("after append: %q partial %v", got, v.partial)
	}
	appendFile(t, path, "r\nfive\n")
	poll(t, m)
	if got := plainText(v); got != "one|two|three|four|five" || v.partial {
		t.Fatalf("after the rest of the line: %q partial %v", got, v.partial)
	}
	poll(t, m) // nothing new
	if got := plainText(v); got != "one|two|three|four|five" {
		t.Fatalf("unchanged file changed the view: %q", got)
	}
}

func TestFollowReloadsRewrittenAndShortenedFile(t *testing.T) {
	m, local := setup(t)
	path := filepath.Join(local, "out.txt")
	writeFile(t, path, "aaaa\nbbbb\n")
	v := viewIn(t, m, 0, "out.txt")

	writeFile(t, path, "cccc\ndddd\neeee\n") // longer, but the start differs
	poll(t, m)
	if got := plainText(v); got != "cccc|dddd|eeee" {
		t.Fatalf("rewritten: %q", got)
	}
	writeFile(t, path, "ffff\n") // shorter: truncated or rotated
	poll(t, m)
	if got := plainText(v); got != "ffff" {
		t.Fatalf("shortened: %q", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	poll(t, m)
	if v.gone == nil || plainText(v) != "ffff" || !strings.Contains(m.View(), "file not found") {
		t.Fatalf("deleted: gone %v %q", v.gone, plainText(v))
	}
	writeFile(t, path, "new\n")
	poll(t, m)
	if v.gone != nil || plainText(v) != "new" {
		t.Fatalf("created again: gone %v %q", v.gone, plainText(v))
	}
}

func TestFollowKeepsPositionWhenScrolledUp(t *testing.T) {
	m, local := setup(t)
	path := filepath.Join(local, "long.log")
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString("line\n")
	}
	writeFile(t, path, b.String())
	v := viewIn(t, m, 0, "long.log")

	appendFile(t, path, "a\nb\n") // at the top: stays there
	poll(t, m)
	if v.y != 0 || v.newLines != 2 || !strings.Contains(m.View(), "+2 new") {
		t.Fatalf("y %d, new %d", v.y, v.newLines)
	}
	press(t, m, "G")
	if v.newLines != 0 {
		t.Errorf("G did not clear the counter: %d", v.newLines)
	}
	appendFile(t, path, "c\n") // at the end: moves along
	poll(t, m)
	if v.y != v.maxY(m.height) || v.doc.Plain[len(v.doc.Plain)-1] != "c" {
		t.Errorf("y %d of %d, last %q", v.y, v.maxY(m.height), v.doc.Plain[len(v.doc.Plain)-1])
	}
}

func TestFollowPaused(t *testing.T) {
	m, local := setup(t)
	path := filepath.Join(local, "run.log")
	writeFile(t, path, "one\n")
	v := viewIn(t, m, 0, "run.log")
	press(t, m, "F")
	appendFile(t, path, "two\n")
	poll(t, m)
	if v.follow || plainText(v) != "one" || !strings.Contains(m.View(), "paused") {
		t.Fatalf("paused tab changed: %q", plainText(v))
	}
	press(t, m, "F")
	poll(t, m)
	if plainText(v) != "one|two" {
		t.Fatalf("after F: %q", plainText(v))
	}
}

func TestFollowKeepsBelowLimit(t *testing.T) {
	m, local := setupWith(t, func(cfg *config.Config, _ *Options) { cfg.ViewerMaxBytes = 40 })
	path := filepath.Join(local, "run.log")
	writeFile(t, path, "0123456789\n")
	v := viewIn(t, m, 0, "run.log")
	for i := 0; i < 5; i++ {
		appendFile(t, path, "abcdefghi"+string(rune('0'+i))+"\n")
		poll(t, m)
	}
	if v.bytes > 40 || !v.cut || !v.tail || v.doc.Plain[len(v.doc.Plain)-1] != "abcdefghi4" {
		t.Fatalf("bytes %d cut %v tail %v: %q", v.bytes, v.cut, v.tail, plainText(v))
	}
}

func TestFollowRemoteFile(t *testing.T) {
	m, _ := setup(t)
	f := m.panes[1].fs
	path := demo.Home + "/project/job.out"
	put := func(s string) {
		w, err := f.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, s); err != nil {
			t.Fatal(err)
		}
		w.Close()
	}
	put("start\n")
	v := viewIn(t, m, 1, "job.out")
	put("start\nstep 1\n")
	poll(t, m)
	if got := plainText(v); got != "start|step 1" {
		t.Fatalf("remote append: %q", got)
	}
}

func TestViewerTabs(t *testing.T) {
	m, local := setup(t)
	for _, n := range []string{"a.log", "b.log", "c.log"} {
		writeFile(t, filepath.Join(local, n), n+"\n")
	}
	a := viewIn(t, m, 0, "a.log")
	press(t, m, "esc")
	if m.viewer != nil || m.mode != modeNormal || len(m.tabs) != 1 {
		t.Fatalf("Esc: viewer %v mode %v tabs %d", m.viewer, m.mode, len(m.tabs))
	}
	b := viewIn(t, m, 0, "b.log")
	press(t, m, "esc")
	c := viewIn(t, m, 0, "c.log")
	if len(m.tabs) != 3 || !strings.Contains(m.View(), "3 c.log") {
		t.Fatalf("tabs %d:\n%s", len(m.tabs), m.View())
	}
	press(t, m, "tab")
	if m.viewer != a {
		t.Fatalf("Tab after the last tab: %s", m.viewer.name)
	}
	press(t, m, "2")
	if m.viewer != b {
		t.Fatalf("2: %s", m.viewer.name)
	}
	press(t, m, "x")
	if m.viewer != c || len(m.tabs) != 2 {
		t.Fatalf("x: shown %s, %d tabs", m.viewer.name, len(m.tabs))
	}

	// a tab in the background gets ● when its file grows
	press(t, m, "esc")
	appendFile(t, filepath.Join(local, "a.log"), "more\n")
	poll(t, m)
	if !a.unseen || !strings.Contains(m.View(), "files 1● 2") {
		t.Fatalf("unseen %v:\n%s", a.unseen, m.View())
	}
	m.panes[0].cursor = 0
	if m.panes[0].currentName() != ".." {
		t.Fatalf("cursor on %q, want a directory", m.panes[0].currentName())
	}
	press(t, m, "o") // on a directory: the one shown last
	if m.viewer != c {
		t.Fatalf("o on a directory: %v", m.viewer)
	}
	press(t, m, "esc")
	if again := viewIn(t, m, 0, "a.log"); again != a || len(m.tabs) != 2 || a.unseen {
		t.Fatalf("opening an open file: new tab %v, %d tabs, unseen %v", again != a, len(m.tabs), a.unseen)
	}
	press(t, m, "x", "x")
	if len(m.tabs) != 0 || m.viewer != nil || m.mode != modeNormal {
		t.Fatalf("closing all: %d tabs, mode %v", len(m.tabs), m.mode)
	}
}

func TestViewerTabsDropOldest(t *testing.T) {
	m, local := setup(t)
	for i := 0; i <= maxTabs; i++ {
		n := string(rune('a'+i)) + ".txt"
		writeFile(t, filepath.Join(local, n), n+"\n")
		viewIn(t, m, 0, n)
		press(t, m, "esc")
	}
	if len(m.tabs) != maxTabs || m.tabs[0].name != "b.txt" {
		t.Fatalf("%d tabs, first %s", len(m.tabs), m.tabs[0].name)
	}
}

// ← → switch between open files, Shift+← → still scroll sideways. e edits the
// shown file, nothing else can be shown until the editor is closed, and the
// tab shows the saved text afterwards.
func TestViewerArrowsAndEditLock(t *testing.T) {
	m, local := setup(t)
	writeFile(t, filepath.Join(local, "a.txt"), "alpha\n")
	writeFile(t, filepath.Join(local, "b.txt"), "beta\n")
	a := viewIn(t, m, 0, "a.txt")
	press(t, m, "esc")
	b := viewIn(t, m, 0, "b.txt")

	press(t, m, "left")
	if m.viewer != a {
		t.Fatalf("←: %s", m.viewer.name)
	}
	press(t, m, "left") // wraps around
	if m.viewer != b {
		t.Fatalf("← wraps: %s", m.viewer.name)
	}
	press(t, m, "right")
	if m.viewer != a {
		t.Fatalf("→: %s", m.viewer.name)
	}
	press(t, m, "shift+right")
	if m.viewer != a || a.x != 8 {
		t.Fatalf("Shift+→: shown %s, x %d", m.viewer.name, a.x)
	}

	press(t, m, "e")
	if m.mode != modeEditor || m.viewer != nil {
		t.Fatalf("e: mode %v", m.mode)
	}
	press(t, m, "tab", "x") // typed into the editor, no tab changes
	if len(m.tabs) != 2 || m.mode != modeEditor {
		t.Fatalf("while editing: %d tabs, mode %v", len(m.tabs), m.mode)
	}
	press(t, m, "ctrl+s")
	press(t, m, "esc")
	if m.mode != modeViewer || m.viewer != a {
		t.Fatalf("after closing the editor: mode %v", m.mode)
	}
	if got := strings.Join(a.doc.Plain, "\n"); !strings.Contains(got, "xalpha") {
		t.Errorf("the tab shows the old text: %q", got)
	}

	// discarding returns to the tab as well, an error in e stays in it
	press(t, m, "e")
	typeText(t, m, "zz")
	press(t, m, "esc", "d")
	if m.mode != modeViewer || m.viewer != a || m.editor != nil {
		t.Fatalf("discard: mode %v", m.mode)
	}
}
