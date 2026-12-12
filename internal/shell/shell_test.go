package shell

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestQuote(t *testing.T) {
	if got := Quote("/work/it's here"); got != `'/work/it'\''s here'` {
		t.Errorf("Quote = %s", got)
	}
}

func TestRemoteCommandLine(t *testing.T) {
	r := &Remote{Wrap: "bash -lc"}
	got := r.commandLine("/work/my dir", "ls -l")
	want := `bash -lc 'cd '\''/work/my dir'\'' && ls -l'`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	r.Wrap = ""
	if got := r.commandLine("/w", "ls"); got != "cd '/w' && ls" {
		t.Errorf("no wrap: %s", got)
	}
}

func TestLocalRunQuotingAndExitCode(t *testing.T) {
	l := NewLocal(nil)
	dir := t.TempDir()
	var cmd string
	if runtime.GOOS == "windows" {
		cmd = `Write-Output "a b"; Write-Output 'c "d"'; Write-Output (Get-Location).Path`
	} else {
		cmd = `echo "a b"; echo 'c "d"'; pwd`
	}
	var out bytes.Buffer
	code, err := l.Run(context.Background(), dir, cmd, &out)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r\n", "\n")), "\n")
	if len(lines) != 3 || lines[0] != "a b" || lines[1] != `c "d"` {
		t.Fatalf("output = %q", lines)
	}
	if !strings.EqualFold(strings.TrimSpace(lines[2]), dir) {
		t.Errorf("ran in %q, want %q", lines[2], dir)
	}

	code, err = l.Run(context.Background(), dir, "exit 3", &out)
	if err != nil || code != 3 {
		t.Errorf("exit code = %d, err %v", code, err)
	}
}

// Errors must arrive as readable text, not as CLIXML.
func TestLocalRunErrorText(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell specific")
	}
	var out bytes.Buffer
	_, err := NewLocal(nil).Run(context.Background(), t.TempDir(), "Get-Item does-not-exist-xyz", &out)
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.Contains(s, "CLIXML") || !strings.Contains(s, "does-not-exist-xyz") {
		t.Errorf("output = %q", s)
	}
}
