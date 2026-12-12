package ui

import (
	"errors"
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

// fakeTmux is a server whose shells run in tmux sessions.
type fakeTmux struct {
	*fakeServer
	mu        sync.Mutex
	kept      []shell.KeptShell // found at the start
	ended     []string
	bars      []string
	reattach  []string
	exits     map[*shell.Session]chan error
	reattachE error
}

func newFakeTmux() *fakeTmux {
	return &fakeTmux{fakeServer: &fakeServer{cwd: demo.Home + "/project"}, exits: map[*shell.Session]chan error{}}
}

func (f *fakeTmux) session(id int, dir, name string) *shell.Session {
	outR, outW := io.Pipe()
	exit := make(chan error, 1)
	s := shell.NewSession(id, dir, io.Discard, outR, func() error { return <-exit },
		func(int, int) error { return nil }, func() error {
			select {
			case exit <- nil:
			default:
			}
			outW.Close()
			return nil
		})
	s.SetTmux(name)
	go io.WriteString(outW, "\x1b]777;ferry-pid;42;tmux\x07$ ")
	f.mu.Lock()
	f.exits[s] = exit
	f.mu.Unlock()
	return s
}

func (f *fakeTmux) Start(id int, dir string, w, h int) (*shell.Session, error) {
	return f.session(id, dir, fmt.Sprintf("ferry-%d-ab12cd", id)), nil
}

// lose ends a shell like a break of the connection: without exit status.
func (f *fakeTmux) lose(s *shell.Session) {
	f.mu.Lock()
	ch := f.exits[s]
	f.mu.Unlock()
	ch <- errors.New("wait: remote command exited without exit status or exit signal")
	<-s.Done()
}

func (f *fakeTmux) Keep(s *shell.Session, keep bool, _ time.Duration) error {
	s.SetTmux(shell.KeptName(s.Tmux(), keep))
	return nil
}

func (f *fakeTmux) Reattach(id int, name, dir string, w, h int) (*shell.Session, error) {
	f.mu.Lock()
	f.reattach = append(f.reattach, name)
	err := f.reattachE
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.session(id, dir, name), nil
}

func (f *fakeTmux) KeptShells(time.Duration) ([]shell.KeptShell, error) { return f.kept, nil }

func (f *fakeTmux) EndTmux(names []string) error {
	f.mu.Lock()
	f.ended = append(f.ended, names...)
	f.mu.Unlock()
	return nil
}

func (f *fakeTmux) TmuxBar(_ *shell.Session, bar string) error {
	f.mu.Lock()
	f.bars = append(f.bars, bar)
	f.mu.Unlock()
	return nil
}

// Ctrl+k inside a shell keeps it: the tab says so, closing ferry ends only
// the sessions that are not kept. k in the tabs undoes it.
func TestKeepShell(t *testing.T) {
	srv := newFakeTmux()
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t", "t", "n") // shells 1 and 2
	waitPID(t, m.shells[1])

	sc.keys = []shell.Action{shell.Keep, shell.Back}
	sc.attached = nil
	press(t, m, "ctrl+s") // shell 2
	if fmt.Sprint(sc.attached) != "[2 2]" {
		t.Fatalf("Keep should attach the same shell again: %v", sc.attached)
	}
	if !m.shells[1].Kept() || m.shells[0].Kept() {
		t.Fatalf("kept: %v %v", m.shells[0].Kept(), m.shells[1].Kept())
	}
	// the bar goes to tmux in the background
	var bar string
	for i := 0; i < 400; i++ {
		srv.mu.Lock()
		if len(srv.bars) >= 2 {
			bar = srv.bars[len(srv.bars)-1]
		}
		srv.mu.Unlock()
		if strings.Contains(bar, "(kept)") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(bar, "#[reverse] 2 ") || !strings.Contains(bar, "(kept)") || !strings.Contains(bar, "Ctrl+k keep") {
		t.Errorf("tmux bar %q", bar)
	}

	// k in the tabs lets shell 2 end with ferry again, and keeps it again
	press(t, m, "t", "k")
	if m.shells[1].Kept() {
		t.Error("k did not undo the keep")
	}
	press(t, m, "k", "esc")
	if !m.shells[1].Kept() {
		t.Error("k did not keep")
	}

	m.Close()
	if fmt.Sprint(srv.ended) != "[ferry-1-ab12cd]" {
		t.Errorf("ended at the close: %v, want only the shell that is not kept", srv.ended)
	}
}

// Switching back and forth sends a session its bar only when it changed:
// each new bar makes tmux draw all its clients again.
func TestTmuxBarOnlyWhenChanged(t *testing.T) {
	srv := newFakeTmux()
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t", "t", "n") // shells 1 and 2, each got its bar
	waitPID(t, m.shells[1])
	count := func() int {
		time.Sleep(50 * time.Millisecond) // the bar goes out in the background
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.bars)
	}
	// shell 1 got its bar while it was alone: once more with both tabs
	sc.keys = []shell.Action{shell.Prev, shell.Back}
	press(t, m, "ctrl+s")
	before := count()
	sc.keys = []shell.Action{shell.Next, shell.Prev, shell.Next, shell.Back}
	press(t, m, "ctrl+s")
	if got := count() - before; got != 0 {
		t.Errorf("%d bars sent for switches without a change", got)
	}
	press(t, m, "t", "k", "esc") // shell 2 kept: its tab changes
	sc.keys = []shell.Action{shell.Prev, shell.Back}
	press(t, m, "ctrl+s")
	if got := count() - before; got != 2 {
		t.Errorf("%d bars after the keep, want one for each session", got)
	}
}

// x in the tabs ends a kept shell for good, with its session.
func TestCloseKeptShell(t *testing.T) {
	srv := newFakeTmux()
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	scriptShells(t, m)
	press(t, m, "tab", "ctrl+t")
	waitPID(t, m.shells[0])
	press(t, m, "t", "k", "x")
	if !strings.Contains(m.confirmText, "kept shell 1") {
		t.Errorf("question %q", m.confirmText)
	}
	press(t, m, "y")
	if len(m.shells) != 0 || fmt.Sprint(srv.ended) != "[ferry-kept-1-ab12cd]" {
		t.Errorf("%d shells, ended %v", len(m.shells), srv.ended)
	}
}

// The kept shells of an earlier ferry come back as tabs at the start.
func TestKeptShellsComeBack(t *testing.T) {
	srv := newFakeTmux()
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	scriptShells(t, m)
	// Init asked already and found none, now there are two
	srv.kept = []shell.KeptShell{{Name: "ferry-kept-3-ef34ab", Dir: "/work/run"}, {Name: "ferry-kept-1-ef34ab", Dir: "/home"}}
	drive(t, m, m.findKeptShells())
	if len(m.shells) != 2 || m.shells[0].ID != 1 || m.shells[1].ID != 2 || m.shellSeq != 2 {
		t.Fatalf("shells after the start: %d, seq %d", len(m.shells), m.shellSeq)
	}
	if m.shells[0].cwd != "/work/run" || !m.shells[0].Kept() || m.shells[0].side != 1 {
		t.Errorf("shell 1: %s kept %v", m.shells[0].cwd, m.shells[0].Kept())
	}
	if !strings.Contains(m.status, "2 kept shells are back") {
		t.Errorf("status %q", m.status)
	}
	press(t, m, "t", "n")
	if len(m.shells) != 3 || m.shells[2].ID != 3 {
		t.Errorf("a new shell after the kept ones: %d shells", len(m.shells))
	}

}

// A break of the connection does not end a shell in tmux: it waits and
// comes back, with the same number.
func TestLostShellComesBack(t *testing.T) {
	srv := newFakeTmux()
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t")
	s := m.shells[0]
	waitPID(t, s)
	old := s.Session

	// still offline: the shell waits, Ctrl+s does not attach it
	m.offline = &offlineStatus{}
	srv.reattachE = errors.New("no connection")
	srv.lose(old)
	drive(t, m, func() tea.Msg { return shellEndedMsg{id: 1} })
	if len(m.shells) != 1 || !s.lost || !strings.Contains(m.status, "comes back after the reconnect") {
		t.Fatalf("lost shell: %d shells, lost %v, %q", len(m.shells), s.lost, m.status)
	}
	sc.attached = nil
	press(t, m, "ctrl+s")
	if len(sc.attached) != 0 {
		t.Errorf("a lost shell was attached")
	}

	// the reconnect brings it back
	m.offline = nil
	srv.reattachE = nil
	drive(t, m, m.reattachLost())
	if s.lost || s.Session == old || m.shellByID(1) != s || fmt.Sprint(srv.reattach) != "[ferry-1-ab12cd]" {
		t.Errorf("after the reconnect: lost %v, reattach %v", s.lost, srv.reattach)
	}
	if !strings.Contains(m.status, "shell 1 is back") {
		t.Errorf("status %q", m.status)
	}
}

// A plain shell (no tmux on the server) cannot be kept: ferry says why.
func TestKeepWithoutTmux(t *testing.T) {
	srv := &fakeServer{cwd: demo.Home + "/project"}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	sc := scriptShells(t, m)
	press(t, m, "tab", "ctrl+t")
	sc.keys = []shell.Action{shell.Keep}
	press(t, m, "ctrl+s")
	if !m.statusErr || !strings.Contains(m.status, "cannot be kept") || len(m.shells) != 1 {
		t.Errorf("status %q", m.status)
	}
}
