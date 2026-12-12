//go:build windows

package shell

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

// A local shell in a pseudo console runs commands in its directory, its
// output keeps arriving in the background, and exit ends it.
func TestLocalShellInPseudoConsole(t *testing.T) {
	dir := t.TempDir()
	l := &Local{Argv: []string{"cmd.exe"}}
	s, err := l.Start(1, dir, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if s.PID() <= 0 {
		t.Errorf("PID %d", s.PID())
	}
	io.WriteString(s.stdin, "echo ferry-%CD%\r")
	hist := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		return string(s.hist)
	}
	base := dir[strings.LastIndex(dir, `\`)+1:]
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(hist(), "ferry-") || !strings.Contains(hist(), base) {
		if time.Now().After(deadline) {
			t.Fatalf("no output with the directory: %q", hist())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.Contains(hist(), "\x1b[?9001h") {
		t.Error("win32-input-mode reached the terminal")
	}
	io.WriteString(s.stdin, "exit\r")
	select {
	case <-s.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("exit did not end the shell")
	}
}

func TestModeFilter(t *testing.T) {
	f := &modeFilter{r: bytes.NewReader([]byte("a\x1b[?9001hb\x1b[?1004hc"))}
	b, _ := io.ReadAll(f)
	if string(b) != "abc" {
		t.Errorf("%q", b)
	}
}
