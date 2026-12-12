package ui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeServer starts shells over pipes and answers the readlink that finds a
// shell's directory.
type fakeServer struct {
	mu  sync.Mutex
	cwd string
	cmd string // answered to the "ps --ppid" that asks what runs in the shell
	ss  []*shell.Session
}

func (f *fakeServer) Run(_ context.Context, _, command string, out io.Writer) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.HasPrefix(command, "readlink /proc/"):
		io.WriteString(out, f.cwd+"\n")
	case strings.HasPrefix(command, "for p in "):
		pids, _, _ := strings.Cut(strings.TrimPrefix(command, "for p in "), ";")
		for _, p := range strings.Fields(pids) {
			fmt.Fprintf(out, "%s %s\n\n", p, f.cmd)
		}
	}
	return 0, nil
}

func (f *fakeServer) setCmd(c string) {
	f.mu.Lock()
	f.cmd = c
	f.mu.Unlock()
}

func (f *fakeServer) Shell(string) tea.ExecCommand { return nil }

func (f *fakeServer) Start(id int, dir string, w, h int) (*shell.Session, error) {
	outR, outW := io.Pipe()
	exit := make(chan error, 1)
	s := shell.NewSession(id, dir, io.Discard, outR, func() error { return <-exit },
		func(int, int) error { return nil }, func() error { exit <- nil; outW.Close(); return nil })
	go io.WriteString(outW, "\x1b]777;ferry-pid;42\x07$ ")
	f.mu.Lock()
	f.ss = append(f.ss, s)
	f.mu.Unlock()
	return s, nil
}

func (f *fakeServer) setCwd(d string) {
	f.mu.Lock()
	f.cwd = d
	f.mu.Unlock()
}

// shellScript replaces the terminal: every attach records the shell and its
// bar and returns the next scripted key, Back when the script is empty.
type shellScript struct {
	attached []int
	bars     []string
	keys     []shell.Action
	started  []int // shells that got waitShell
}

func scriptShells(t *testing.T, m *Model) *shellScript {
	t.Helper()
	sc := &shellScript{}
	m.termOut = io.Discard
	m.execAttach = func(a *attachExec, done func(error) tea.Msg) tea.Cmd {
		return func() tea.Msg { return done(a.Run()) }
	}
	m.attachShellNow = func(s *bgShell, _ shell.Keys, bar, _ string) (shell.Action, error) {
		sc.attached = append(sc.attached, s.ID)
		sc.bars = append(sc.bars, bar)
		if len(sc.keys) == 0 {
			return shell.Back, nil
		}
		k := sc.keys[0]
		sc.keys = sc.keys[1:]
		return k, nil
	}
	m.waitShell = func(s *bgShell) tea.Cmd { sc.started = append(sc.started, s.ID); return nil }
	return sc
}

func waitPID(t *testing.T, s *bgShell) {
	t.Helper()
	for i := 0; i < 400 && s.PID() == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if s.PID() == 0 {
		t.Fatal("PID not received")
	}
}

// S opens a background shell, Ctrl+s returns to it, the server pane follows
// a cd in the shell, t shows the shells as tabs, opens and closes them.
func TestBackgroundShells(t *testing.T) {
	srv := &fakeServer{cwd: demo.Home + "/project"}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)

	press(t, m, "tab", "ctrl+t")
	if len(m.shells) != 1 || len(sc.attached) != 1 {
		t.Fatalf("S: %d shells, attached %v", len(m.shells), sc.attached)
	}
	if !strings.Contains(m.View(), "shells 1") {
		t.Errorf("status line does not show the shell")
	}
	waitPID(t, m.shells[0])

	// a cd in the shell moves the server pane on the way back
	srv.setCwd(demo.Home + "/project/data")
	press(t, m, "ctrl+s")
	if len(sc.attached) != 2 || sc.attached[1] != 1 {
		t.Fatalf("Ctrl+s attached %v", sc.attached)
	}
	if got := m.panes[1].cwd; got != demo.Home+"/project/data" {
		t.Errorf("server pane in %s, want the shell's directory", got)
	}

	// navigating in ferry and returning without a cd keeps the pane
	press(t, m, "backspace", "ctrl+s")
	if got := m.panes[1].cwd; got != demo.Home+"/project" {
		t.Errorf("server pane jumped to %s although the shell did not cd", got)
	}

	// t shows the shells as tabs, n opens another one, it becomes the last shell
	press(t, m, "t")
	if m.mode != modeShells || !strings.Contains(m.View(), "/project/data") || !strings.Contains(m.View(), "+ new") {
		t.Fatalf("shell tabs not shown:\n%s", m.View())
	}
	press(t, m, "n")
	if len(m.shells) != 2 || m.lastShell != 2 {
		t.Fatalf("n: %d shells, last %d", len(m.shells), m.lastShell)
	}

	// t starts on the last shell, ← goes to shell 1, x closes it after a question
	press(t, m, "t", "left", "x")
	if m.mode != modeConfirm || !strings.Contains(m.confirmText, "shell 1") {
		t.Fatalf("x: mode %v, %q", m.mode, m.confirmText)
	}
	press(t, m, "y")
	if len(m.shells) != 1 || m.shells[0].ID != 2 || m.mode != modeShells {
		t.Errorf("after closing shell 1: %d shells, mode %v", len(m.shells), m.mode)
	}
	if !srv.ss[0].Exited() {
		<-srv.ss[0].Done()
	}
	press(t, m, "esc")

	// a shell that ends in the background disappears from the list
	m.Update(shellEndedMsg{id: 2})
	if len(m.shells) != 0 || strings.Contains(m.View(), "Ctrl+s t") {
		t.Errorf("ended shell still listed")
	}
}

// Inside the shells Ctrl+PgDn switches to the next one and Ctrl+t opens a
// new one in the directory of the shown shell, without the panes between.
func TestSwitchingInsideTheShells(t *testing.T) {
	srv := &fakeServer{cwd: demo.Home + "/project"}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t", "t", "n") // shells 1 and 2, 2 is the last
	waitPID(t, m.shells[1])

	sc.attached, sc.bars = nil, nil
	sc.keys = []shell.Action{shell.Next, shell.Back}
	press(t, m, "ctrl+s")
	if fmt.Sprint(sc.attached) != "[2 1]" || m.lastShell != 1 {
		t.Fatalf("Next: attached %v, last %d", sc.attached, m.lastShell)
	}
	if bar := sc.bars[1]; !strings.Contains(bar, "\x1b[7m 1 ") || !strings.Contains(bar, "Ctrl+← Ctrl+→ switch") {
		t.Errorf("bar %q", bar)
	}

	srv.setCwd(demo.Home + "/project/data") // shell 1 went there
	sc.attached, sc.started = nil, nil
	sc.keys = []shell.Action{shell.New, shell.Back}
	press(t, m, "ctrl+s")
	if len(m.shells) != 3 || len(sc.attached) != 2 || sc.attached[1] != 3 || m.lastShell != 3 {
		t.Fatalf("New: %d shells, attached %v", len(m.shells), sc.attached)
	}
	if m.shells[2].cwd != demo.Home+"/project/data" {
		t.Errorf("new shell in %s, want the directory of shell 1", m.shells[2].cwd)
	}
	if len(sc.started) != 1 || sc.started[0] != 3 {
		t.Errorf("waitShell for %v, want the new shell 3", sc.started)
	}

	// exit in a shell goes back to the panes and drops it
	sc.keys = []shell.Action{shell.Exited}
	press(t, m, "ctrl+s")
	if len(m.shells) != 2 || m.shellByID(3) != nil || m.mode != modeNormal {
		t.Errorf("after exit: %d shells", len(m.shells))
	}
}

// A tab shows what the shell runs now, so two shells in the same directory
// can be told apart; an idle shell falls back to its place.
func TestShellTabShowsTheRunningCommand(t *testing.T) {
	srv := &fakeServer{cwd: demo.Home + "/project"}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t")
	waitPID(t, m.shells[0])

	srv.setCmd("snakemake")
	m.labels.reset() // in ferry the cache is older than 10 s by then
	sc.keys = []shell.Action{shell.Back}
	press(t, m, "ctrl+s")
	if bar := sc.bars[len(sc.bars)-1]; !strings.Contains(bar, " 1 snakemake ") {
		t.Errorf("bar %q, want the running command", bar)
	}

	srv.setCmd("")
	m.labels.reset()
	sc.keys = []shell.Action{shell.Back}
	press(t, m, "ctrl+s")
	if bar := sc.bars[len(sc.bars)-1]; !strings.Contains(bar, m.shellPlace(m.shells[0])) {
		t.Errorf("bar %q, want the shell's place while idle", bar)
	}
}

// Output that arrives while ferry is shown marks the shell with ● in the
// status line, and the redraw comes without a key press.
func TestShellUnseenMarker(t *testing.T) {
	srv := &fakeServer{cwd: demo.Home + "/project"}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	scriptShells(t, m)
	press(t, m, "tab", "ctrl+t")
	s := m.shells[0]
	// the fake never attaches for real, so its prompt counts as unseen
	msg := waitShell(s)()
	if _, ok := msg.(shellOutputMsg); !ok {
		t.Fatalf("waitShell returned %T", msg)
	}
	m.Update(msg)
	if !strings.Contains(m.View(), "shells 1●") {
		t.Errorf("no ● for unseen output in the status line")
	}
}

// Wrong keys in [shell_keys] are reported, the others still work.
func TestShellKeysFromTheConfig(t *testing.T) {
	m, _ := setupWith(t, func(c *config.Config, _ *Options) { c.ShellKeys = map[string]string{"back": "ctrl+q", "new": "s"} })
	if !m.statusErr || !strings.Contains(m.status, "[shell_keys]") {
		t.Errorf("status %q", m.status)
	}
	if m.cfg.ShellKeys["next"] != "ctrl+right ctrl+pgdown" {
		t.Errorf("missing actions not filled in: %v", m.cfg.ShellKeys)
	}
	if !strings.Contains(m.shellBar(&bgShell{Session: shell.NewSession(1, "/", io.Discard, strings.NewReader(""),
		func() error { return nil }, func(int, int) error { return nil }, func() error { return nil })}), "Ctrl+q ferry") {
		t.Error("the bar does not show the configured key")
	}
}
