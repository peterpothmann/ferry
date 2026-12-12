package shell

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// "tmux ls" gives kept sessions to bring back and stale ones to remove:
// not kept and without a client, their ferry is gone. Other sessions of the
// user are left alone.
func TestParseSessions(t *testing.T) {
	out := "ferry-kept-2-ab12cd 0 /work/me/run 1\n" +
		"ferry-1-ab12cd 0 /home/me\n" +
		"ferry-3-ef34ab 1 /home/me\n" + // another ferry still uses it
		"main 0 /home/me\r\n" +
		"ferry-kept-1-ef34ab 1 /tmp\n"
	kept, stale := parseSessions(out)
	if len(kept) != 2 || kept[0] != (KeptShell{Name: "ferry-kept-2-ab12cd", Dir: "/work/me/run 1"}) ||
		kept[1].Name != "ferry-kept-1-ef34ab" {
		t.Errorf("kept %+v", kept)
	}
	if len(stale) != 1 || stale[0] != "ferry-1-ab12cd" {
		t.Errorf("stale %v", stale)
	}
}

func TestKeptName(t *testing.T) {
	if got := KeptName("ferry-1-ab12cd", true); got != "ferry-kept-1-ab12cd" {
		t.Errorf("keep: %s", got)
	}
	if got := KeptName("ferry-kept-1-ab12cd", false); got != "ferry-1-ab12cd" {
		t.Errorf("not kept: %s", got)
	}
	r := &Remote{}
	a, b := r.tmuxName(1), r.tmuxName(10)
	if strings.HasPrefix(b, a) || !strings.HasPrefix(a, "ferry-1-") {
		t.Errorf("names %s %s: one is the beginning of the other", a, b)
	}
}

func TestTmuxEscape(t *testing.T) {
	if got := TmuxEscape("50% #1"); got != "50%% ##1" {
		t.Errorf("%q", got)
	}
}

// The scripts are valid sh. A real tmux is not needed for that.
func TestTmuxScriptsAreValidShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for name, script := range map[string]string{
		"start":    startScript("ferry-1-ab12cd", "/work/it's here"),
		"reattach": reattachScript("ferry-kept-1-ab12cd"),
	} {
		if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s\n%s", name, err, out, script)
		}
	}
}

// The watcher of a kept session ends it after the limit at the prompt
// without ferry, and leaves it while a job runs or a ferry is attached.
// tmux and ps are small fakes, the state is in files.
func TestWatcherEndsIdleKeptShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	old := watchTick
	watchTick = time.Second
	t.Cleanup(func() { watchTick = old })

	run := func(t *testing.T, clients, children string) bool {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		os.Mkdir(bin, 0o755)
		state := filepath.ToSlash(dir)
		write := func(name, body string) {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write("tmux", `case "$1" in
has-session) [ ! -e `+state+`/killed ] ;;
list-clients) printf '%s' '`+clients+`' ;;
list-panes) echo 42 ;;
kill-session) touch `+state+`/killed ;;
esac
`)
		write("ps", `printf '%s' '`+children+`'`)
		cmd := exec.Command(sh, "-c", watchScript(2*time.Second), "ferry-watch", "ferry-kept-1-ab12cd")
		cmd.Env = append(os.Environ(), "PATH="+filepath.ToSlash(bin)+":"+os.Getenv("PATH"))
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		_, err := os.Stat(filepath.Join(dir, "killed"))
		return err == nil
	}
	if !run(t, "", "") {
		t.Error("an idle kept shell without ferry was not ended")
	}
	if run(t, "", "4711\n") {
		t.Error("a shell with a running job was ended")
	}
	if run(t, "/dev/pts/3\n", "") {
		t.Error("a shell that a ferry shows was ended")
	}
}

// The command that starts a watcher ends at once and closes its output,
// although the watcher goes on: ferry waits for both before it goes on
// (Ctrl+k took 5 s, the timeout, when the watcher kept the output open).
func TestWatchCmdReturnsAtOnce(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	old := watchTick
	watchTick = 200 * time.Millisecond
	t.Cleanup(func() { watchTick = old })
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	stop := filepath.ToSlash(filepath.Join(dir, "stop"))
	for name, body := range map[string]string{
		"tmux":  `case "$1" in has-session) [ ! -e ` + stop + ` ] ;; list-clients) echo /dev/pts/1 ;; esac`,
		"pgrep": "exit 1",
	} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755)
	}
	t.Cleanup(func() { // the watcher ends with its session
		os.WriteFile(filepath.Join(dir, "stop"), nil, 0o644)
		time.Sleep(500 * time.Millisecond)
	})
	cmd := exec.Command(sh, "-c", watchCmd([]string{"ferry-kept-1-ab12cd"}, time.Minute))
	cmd.Env = append(os.Environ(), "PATH="+filepath.ToSlash(bin)+":"+os.Getenv("PATH"))
	start := time.Now()
	done := make(chan error, 1)
	go func() { _, err := cmd.Output(); done <- err }() // Output waits for the output to close
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the command waits for the watcher")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

// The hook prints nothing and never fails, whether there is something to
// end or not: tmux would show "returned 1" over the shell and take its keys.
func TestOrphanHookIsSilent(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	hook := orphanHook("ferry-1-ab12cd")
	inner := strings.TrimSuffix(strings.TrimPrefix(hook, "run-shell -b '"), "'")
	if inner == hook || strings.Contains(inner, "'") {
		t.Fatalf("hook %q", hook)
	}
	for _, tc := range []struct{ name, tmux string }{
		{"session gone", `echo "no session"; exit 1`},
		{"a client is attached", `case "$1" in has-session) exit 0 ;; list-clients) echo /dev/pts/1 ;; esac`},
		{"orphaned", `case "$1" in has-session) exit 0 ;; kill-session) echo killed; exit 0 ;; esac`},
	} {
		bin := filepath.Join(t.TempDir(), "bin")
		os.Mkdir(bin, 0o755)
		os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\n"+tc.tmux+"\n"), 0o755)
		os.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/sh\n"), 0o755)
		cmd := exec.Command(sh, "-c", inner)
		cmd.Env = append(os.Environ(), "PATH="+filepath.ToSlash(bin)+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Errorf("%s: %v %q", tc.name, err, out)
		}
	}
	if out, err := exec.Command(sh, "-n", "-c", rehookCmd([]string{"ferry-kept-1-ab12cd"})).CombinedOutput(); err != nil {
		t.Errorf("rehook: %v %s", err, out)
	}
}

// The command that starts watchers is valid sh.
func TestWatchCmdIsValidShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	script := watchCmd([]string{"ferry-kept-1-ab12cd", "ferry-kept-2-ab12cd"}, 5*time.Minute)
	if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil {
		t.Errorf("%v %s\n%s", err, out, script)
	}
}

// Without tmux on the server the start script falls back to a login shell.
func TestStartScriptWithoutTmux(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	script := strings.Replace(startScript("ferry-1-ab12cd", "/"), `exec "${SHELL:-/bin/bash}" -l`, "echo plain", 1)
	cmd := exec.Command(sh, "-c", script)
	cmd.Env = []string{"PATH=/nonexistent"} // no tmux
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(string(out), "plain\n") || strings.Contains(string(out), ";tmux") {
		t.Errorf("%v %q", err, out)
	}
}

// The marker of a shell in tmux says so: then the session counts, its name
// tells whether it is kept.
func TestSessionInTmux(t *testing.T) {
	f := newFake(t)
	f.s.mu.Lock()
	f.s.tmux = "ferry-1-ab12cd"
	f.s.mu.Unlock()
	if f.s.Tmux() != "" {
		t.Error("tmux before the marker")
	}
	f.outW.Write([]byte(pidMarker + "4711;tmux;/dev/pts/7\x07$ "))
	waitFor(t, "pid", func() bool { return f.s.PID() == 4711 })
	if f.s.Tmux() != "ferry-1-ab12cd" || f.s.Kept() || f.s.clientTTY() != "/dev/pts/7" {
		t.Errorf("tmux %q kept %v tty %q", f.s.Tmux(), f.s.Kept(), f.s.clientTTY())
	}
	f.s.SetTmux("ferry-kept-1-ab12cd")
	if !f.s.Kept() {
		t.Error("not kept after the rename")
	}
}

// The first key after the mouse ends the copy mode of tmux before it goes
// to the shell, so you can type on after a selection or after scrolling.
func TestTypingEndsCopyMode(t *testing.T) {
	f := newFake(t)
	var mu sync.Mutex
	var events []string
	f.s.leaveMode = func() {
		mu.Lock()
		events = append(events, "leave after "+strconv.Quote(f.input()))
		mu.Unlock()
	}
	inR, inW := io.Pipe()
	res := make(chan Action)
	go func() {
		a, _ := f.s.attach(inR, func() { inW.Close() }, &syncWriter{}, size, DefaultKeys(), "", "")
		res <- a
	}()
	inW.Write([]byte("ls"))                                       // no mouse yet: nothing to leave
	inW.Write([]byte("\x1b[<0;10;5M\x1b[<32;20;5M\x1b[<0;20;5m")) // a selection
	waitFor(t, "mouse forwarded", func() bool { return strings.Contains(f.input(), "20;5m") })
	inW.Write([]byte("\x1b[I")) // focus report: no key
	inW.Write([]byte("x"))
	waitFor(t, "key", func() bool { return strings.HasSuffix(f.input(), "x") })
	inW.Write([]byte("y")) // second key: the mode is gone already
	waitFor(t, "second key", func() bool { return strings.HasSuffix(f.input(), "y") })
	inW.Write([]byte{DetachKey})
	<-res
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 || strings.HasSuffix(events[0], `x"`) || !strings.Contains(events[0], "20;5m") {
		t.Errorf("leave calls %v, want one, after the mouse and before x", events)
	}
}

// After the mouse the first key ends the copy mode, ↑ too (the last
// command). After Shift/Ctrl+↑ the arrows, y, Enter and Esc go to tmux,
// other keys end the copy mode first.
func TestCopyModeKeys(t *testing.T) {
	cases := []struct {
		name  string
		input []string
		leave int
	}{
		{"wheel, then up brings the last command", []string{"\x1b[<64;10;5M", "\x1b[A", "\x1b[A"}, 1},
		{"wheel, then Enter", []string{"\x1b[<64;10;5M", "\r", "l"}, 1},
		{"wheel, then Esc", []string{"\x1b[<64;10;5M", "\x1b", "l"}, 0},
		{"wheel, then Shift+up marks", []string{"\x1b[<64;10;5M", "\x1b[1;2A", "\x1b[A", "\x1b[5~", "y", "l"}, 0},
		{"Shift+up, marking, moving, then y", []string{"\x1b[1;2A", "\x1b[1;2A", "\x1b[A\x1b[B", "\x1b[6~", "y", "l"}, 0},
		{"Ctrl+up, then a letter", []string{"\x1b[1;5A", "\x1b[1;5B", "l", "s"}, 1},
		{"Shift+up, then Esc", []string{"\x1b[1;2A", "\x1b", "l"}, 0},
		{"Shift+up, then the mouse, then up", []string{"\x1b[1;2A", "\x1b[<0;10;5M\x1b[<0;10;5m", "\x1b[A"}, 1},
		{"plain up and Enter at the prompt", []string{"\x1b[A", "\r", "l"}, 0},
	}
	for _, c := range cases {
		s := &Session{}
		n := 0
		s.leaveMode = func() { n++ }
		for _, in := range c.input {
			s.beforeInput([]byte(in))
		}
		if n != c.leave {
			t.Errorf("%s: %d leave calls, want %d", c.name, n, c.leave)
		}
	}
}

// Output during Quiet, a redraw that ferry caused, is no news.
func TestSessionQuiet(t *testing.T) {
	f := newFake(t)
	f.outW.Write([]byte(pidMarker + "1\x07"))
	waitFor(t, "pid", func() bool { return f.s.PID() == 1 })
	f.s.Quiet(time.Hour)
	f.outW.Write([]byte("status line"))
	time.Sleep(20 * time.Millisecond)
	if f.s.Unseen() {
		t.Error("a redraw during Quiet counts as unseen")
	}
	f.s.Quiet(0)
	f.outW.Write([]byte("job done"))
	waitFor(t, "unseen", f.s.Unseen)
}

// A shell without exit status lost the connection, an exit is no loss.
func TestSessionLost(t *testing.T) {
	f := newFake(t)
	f.exit <- errors.New("wait: remote command exited without exit status or exit signal")
	<-f.s.Done()
	if !f.s.Lost() {
		t.Error("not lost")
	}
	g := newFake(t)
	g.exit <- nil
	<-g.s.Done()
	if g.s.Lost() {
		t.Error("an exit counts as lost")
	}
}

// Mouse reports and bracketed paste that the shell (tmux) switched on are
// switched off when ferry takes the terminal back and on again on return.
func TestSessionTerminalModes(t *testing.T) {
	f := newFake(t)
	f.outW.Write([]byte(pidMarker + "1\x07\x1b[?1000h\x1b[?1002;1006h\x1b[?2004h\x1b[?2004l\x1b[?25l"))
	waitFor(t, "modes", func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return f.s.modes[1006] && f.s.modes[2004] == false && len(f.s.modes) == 4
	})
	inR, inW := io.Pipe()
	term := &syncWriter{}
	res := make(chan Action)
	go func() {
		a, _ := f.s.attach(inR, func() { inW.Close() }, term, size, DefaultKeys(), "", "")
		res <- a
	}()
	waitFor(t, "modes on", func() bool {
		s := term.String()
		return strings.Contains(s, "\x1b[?1000h") && strings.Contains(s, "\x1b[?1002h") && strings.Contains(s, "\x1b[?1006h")
	})
	inW.Write([]byte{DetachKey})
	<-res
	got := term.String()
	_, got, _ = strings.Cut(got, "\x1b[?25l") // after the history
	for _, off := range []string{"\x1b[?1000l", "\x1b[?1002l", "\x1b[?1006l"} {
		if !strings.Contains(got, off) {
			t.Errorf("%q not switched off: %q", off, got)
		}
	}
	if strings.Contains(got, "2004") || strings.Contains(got, "?25") {
		t.Errorf("modes that are off or not tracked were sent: %q", got)
	}
}
