package ui

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ferry/internal/demo"
	"ferry/internal/fsys"
	"ferry/internal/link"
	"ferry/internal/sshx"

	tea "github.com/charmbracelet/bubbletea"
)

type fakeLink struct {
	retries, logins int
	checkOK, wait   bool
}

func (f *fakeLink) Events() <-chan link.Event { return nil }
func (f *fakeLink) Retry()                    { f.retries++ }
func (f *fakeLink) Check() bool               { return f.checkOK }
func (f *fakeLink) Login(sshx.Prompter) error { f.logins++; return nil }
func (f *fakeLink) Waiting() bool             { return f.wait }

// flakyFS loses the connection when a file named broken is created.
type flakyFS struct {
	fsys.FS
	broken string
	down   *atomic.Bool
}

func (f flakyFS) Create(p string) (io.WriteCloser, error) {
	if f.down.Load() && path.Base(p) == f.broken {
		return nil, link.ErrDown
	}
	return f.FS.Create(p)
}

func setupLink(t *testing.T) (*Model, string, *fakeLink, *atomic.Bool) {
	t.Helper()
	m, local := setup(t)
	l := &fakeLink{}
	m.link = l
	m.linkWait = func(Link) tea.Cmd { return nil }
	down := &atomic.Bool{}
	m.panes[1].fs = flakyFS{FS: m.panes[1].fs, broken: "b.txt", down: down}
	for _, n := range []string{"a.txt", "b.txt"} {
		os.WriteFile(filepath.Join(local, n), []byte("text of "+n), 0o644)
	}
	press(t, m, "ctrl+r") // the panes see the new files
	return m, local, l, down
}

func remoteText(t *testing.T, m *Model, name string) string {
	t.Helper()
	r, err := m.panes[1].fs.Open(demo.Home + "/project/" + name)
	if err != nil {
		return ""
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

// A copy that the break interrupts waits, Ctrl+r tries to connect, and after
// the reconnect the copy goes on without copying a.txt again.
func TestTransferWaitsForTheReconnect(t *testing.T) {
	m, _, l, down := setupLink(t)
	down.Store(true)
	press(t, m, "a", "c")
	if len(m.xfers) != 1 || !m.xfers[0].paused || !strings.Contains(m.status, "interrupted") {
		t.Fatalf("xfers %d, status %q", len(m.xfers), m.status)
	}
	if remoteText(t, m, "a.txt") != "text of a.txt" || remoteText(t, m, "b.txt") != "" {
		t.Fatal("a.txt should be copied, b.txt not")
	}
	if !strings.Contains(m.xferSummary(), "waits") {
		t.Errorf("summary %q", m.xferSummary())
	}

	m.Update(linkEventMsg{link.Event{State: link.Down}})
	if m.offline == nil || !strings.Contains(m.View(), "offline") {
		t.Fatalf("Down: offline %v", m.offline)
	}
	press(t, m, "ctrl+r")
	if l.retries != 1 {
		t.Errorf("Ctrl+r while offline: %d retries", l.retries)
	}

	down.Store(false)
	_, cmd := m.Update(linkEventMsg{link.Event{State: link.Up}})
	drive(t, m, cmd)
	if m.offline != nil || len(m.xfers) != 0 {
		t.Fatalf("Up: offline %v, %d transfers", m.offline, len(m.xfers))
	}
	if remoteText(t, m, "b.txt") != "text of b.txt" || !strings.Contains(m.status, "✓ 1 file(s)") {
		t.Errorf("after the reconnect: b.txt %q, status %q", remoteText(t, m, "b.txt"), m.status)
	}
}

// If the server still answers, the break was short and the copy goes on at once.
func TestTransferGoesOnWhenTheServerAnswers(t *testing.T) {
	m, _, l, down := setupLink(t)
	l.checkOK = true
	down.Store(true)
	m.panes[0].cursor = 0
	for m.panes[0].currentName() != "b.txt" {
		m.panes[0].move(1)
	}
	_, cmd := m.Update(key("c"))
	down.Store(false) // back before the check
	drive(t, m, cmd)
	if len(m.xfers) != 0 || remoteText(t, m, "b.txt") != "text of b.txt" {
		t.Fatalf("%d transfers, status %q", len(m.xfers), m.status)
	}
}

func TestLoginGetsTheTerminal(t *testing.T) {
	m, _, l, _ := setupLink(t)
	var ran tea.ExecCommand
	m.execLogin = func(c tea.ExecCommand, done tea.ExecCallback) tea.Cmd {
		ran = c
		return func() tea.Msg { return done(c.Run()) }
	}
	l.wait = true
	_, cmd := m.Update(linkEventMsg{link.Event{State: link.NeedLogin}})
	drive(t, m, cmd)
	if _, ok := ran.(*loginExec); !ok || l.logins != 1 {
		t.Fatalf("no login: %T, %d", ran, l.logins)
	}
	if !strings.Contains(m.offlineSummary(), "Ctrl+r log in") {
		t.Errorf("summary %q", m.offlineSummary())
	}
	m.Update(loginDoneMsg{err: io.EOF})
	if !m.statusErr || !strings.Contains(m.status, "login failed") {
		t.Errorf("status %q", m.status)
	}
}
