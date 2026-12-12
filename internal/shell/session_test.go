package shell

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeShell connects a Session to pipes: the test writes shell output and
// reads what the session sends to the shell.
type fakeShell struct {
	s       *Session
	outW    *io.PipeWriter // shell output
	inR     *io.PipeReader // what the shell receives
	exit    chan error
	mu      sync.Mutex
	got     bytes.Buffer // shell input
	resizes []string
}

func newFake(t *testing.T) *fakeShell {
	t.Helper()
	f := &fakeShell{exit: make(chan error, 1)}
	outR, outW := io.Pipe()
	inR, inW := io.Pipe()
	f.outW, f.inR = outW, inR
	go func() {
		b := make([]byte, 256)
		for {
			n, err := inR.Read(b)
			f.mu.Lock()
			f.got.Write(b[:n])
			f.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	f.s = NewSession(1, "/work", inW, outR, func() error { return <-f.exit },
		func(h, w int) error {
			f.mu.Lock()
			f.resizes = append(f.resizes, fmt.Sprintf("%dx%d", h, w))
			f.mu.Unlock()
			return nil
		},
		func() error { f.exit <- nil; return nil })
	t.Cleanup(func() { outW.Close(); inW.Close() })
	return f
}

func (f *fakeShell) input() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got.String()
}

// syncWriter is a terminal that tests can read while the session writes.
type syncWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func size() (int, int) { return 80, 24 }

// The PID marker is removed from the output, output in the background is
// kept and shown on the next attach.
func TestSessionPIDAndBackgroundOutput(t *testing.T) {
	f := newFake(t)
	f.outW.Write([]byte(pidMarker + "4711\x07"))
	f.outW.Write([]byte("$ "))
	waitFor(t, "pid", func() bool { return f.s.PID() == 4711 })
	waitFor(t, "unseen", f.s.Unseen)

	inR, inW := io.Pipe()
	term := &syncWriter{}
	res := make(chan Action)
	go func() {
		a, _ := f.s.attach(inR, func() { inW.Close() }, term, size, DefaultKeys(), "", "")
		res <- a
	}()
	waitFor(t, "prompt on attach", func() bool { return strings.HasSuffix(term.String(), "$ ") })
	if strings.Contains(term.String(), "777") {
		t.Errorf("PID marker shown: %q", term.String())
	}
	inW.Write([]byte("ls\r"))
	waitFor(t, "input forwarded", func() bool { return f.input() == "ls\r" })
	f.outW.Write([]byte("a.txt\r\n"))
	waitFor(t, "live output", func() bool { return strings.Contains(term.String(), "a.txt") })

	// Ctrl+s detaches, the shell does not see it
	inW.Write([]byte("x\x13y"))
	if a := <-res; a != Back {
		t.Fatalf("Ctrl+s gave %v", a)
	}
	if got := f.input(); got != "ls\rx" {
		t.Errorf("shell received %q", got)
	}
	if f.s.Exited() {
		t.Fatal("shell ended on detach")
	}

	// background output appears on the next attach, not before
	f.outW.Write([]byte("job done\r\n"))
	waitFor(t, "unseen after detach", f.s.Unseen)
	if strings.Contains(term.String(), "job done") {
		t.Errorf("background output reached the terminal")
	}
	inR2, inW2 := io.Pipe()
	term2 := &syncWriter{}
	go func() {
		a, _ := f.s.attach(inR2, func() { inW2.Close() }, term2, size, DefaultKeys(), "TABS", "ferry: shell 1")
		res <- a
	}()
	waitFor(t, "kept output", func() bool { return strings.Contains(term2.String(), "job done") })
	if got := term2.String(); got != "\x1b]0;ferry: shell 1\x07\x1b[H\x1b[2JTABS\r\n$ a.txt\r\njob done\r\n" {
		t.Errorf("the screen does not show the bar above the last output: %q", got)
	}

	// the shell ends: attach returns without detaching
	f.exit <- nil
	if a := <-res; a != Exited {
		t.Errorf("exit reported as %v", a)
	}
	if !f.s.Exited() {
		t.Error("Exited is false after the shell ended")
	}
}

// Output without the marker passes through unchanged.
func TestSessionWithoutPIDMarker(t *testing.T) {
	f := newFake(t)
	f.outW.Write([]byte("Welcome to the cluster\r\n"))
	waitFor(t, "unseen", f.s.Unseen)
	if f.s.PID() != 0 {
		t.Errorf("PID %d", f.s.PID())
	}
	f.s.mu.Lock()
	got := string(f.s.hist)
	f.s.mu.Unlock()
	if got != "Welcome to the cluster\r\n" {
		t.Errorf("history %q", got)
	}
}

// A full-screen program in the background comes back on the alternate
// screen.
func TestSessionAltScreen(t *testing.T) {
	f := newFake(t)
	f.outW.Write([]byte(pidMarker + "1\x07\x1b[?1049h vim"))
	waitFor(t, "alt", func() bool { f.s.mu.Lock(); defer f.s.mu.Unlock(); return f.s.alt })
	inR, inW := io.Pipe()
	term := &syncWriter{}
	res := make(chan Action)
	go func() {
		a, _ := f.s.attach(inR, func() { inW.Close() }, term, size, DefaultKeys(), "TABS", "")
		res <- a
	}()
	waitFor(t, "alt on attach", func() bool { return strings.Contains(term.String(), "\x1b[?1049h") })
	inW.Write([]byte{DetachKey})
	<-res
	f.outW.Write([]byte("\x1b[?1049l"))
	waitFor(t, "alt off", func() bool { f.s.mu.Lock(); defer f.s.mu.Unlock(); return !f.s.alt })
}
