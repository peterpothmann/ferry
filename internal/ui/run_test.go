package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/demo"
)

func TestNewFileAndDirectory(t *testing.T) {
	m, local := setup(t)
	press(t, m, "f")
	typeText(t, m, "notes.txt")
	press(t, m, "enter")
	if st, err := os.Stat(filepath.Join(local, "notes.txt")); err != nil || st.Size() != 0 {
		t.Fatalf("file not created: %v (status %q)", err, m.status)
	}
	if m.panes[0].currentName() != "notes.txt" {
		t.Errorf("cursor on %q, want notes.txt", m.panes[0].currentName())
	}

	// an existing file must not be truncated
	if err := os.WriteFile(filepath.Join(local, "keep.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	press(t, m, "f")
	typeText(t, m, "keep.txt")
	press(t, m, "enter")
	if b, _ := os.ReadFile(filepath.Join(local, "keep.txt")); string(b) != "data" {
		t.Errorf("existing file changed to %q", b)
	}
	if !m.statusErr || !strings.Contains(m.status, "already exists") {
		t.Errorf("status = %q", m.status)
	}

	// remote side: new directory and new file
	press(t, m, "tab", "n")
	typeText(t, m, "runs")
	press(t, m, "enter")
	if e, err := m.panes[1].fs.Stat(demo.Home + "/project/runs"); err != nil || !e.IsDir {
		t.Fatalf("remote dir: %v", err)
	}
	press(t, m, "f")
	typeText(t, m, "job.sh")
	press(t, m, "enter")
	if _, err := m.panes[1].fs.Stat(demo.Home + "/project/job.sh"); err != nil {
		t.Fatalf("remote file: %v", err)
	}
}

func TestRunLocalCommand(t *testing.T) {
	m, local := setup(t)
	press(t, m, ":")
	typeText(t, m, "echo hello-ferry")
	press(t, m, "enter")
	if m.viewer == nil {
		t.Fatal("no output view")
	}
	if m.run != nil || m.viewer.live {
		t.Fatal("command still marked as running")
	}
	out := strings.Join(m.viewer.doc.Plain, "\n")
	if !strings.Contains(out, "hello-ferry") {
		t.Errorf("output = %q, notes %v", out, m.viewer.doc.Notes)
	}
	if got := m.viewer.doc.Notes; len(got) != 1 || got[0] != "exit 0" {
		t.Errorf("notes = %v", got)
	}
	press(t, m, "esc")

	// history: ":" then up recalls the last command
	press(t, m, ":")
	_, _ = m.Update(key("up"))
	if m.input.Value() != "echo hello-ferry" {
		t.Errorf("history = %q", m.input.Value())
	}
	press(t, m, "esc")
	_ = local
}

func TestRunNotAvailableOnDemoRemote(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab", ":")
	if m.mode != modeNormal || !m.statusErr {
		t.Errorf("mode %v, status %q", m.mode, m.status)
	}
}

func TestAppendOutputHandlesCarriageReturn(t *testing.T) {
	v := &viewer{match: -1}
	v.appendOutput([]byte("progress 10%\rprogress 50%"), 30)
	v.appendOutput([]byte("\rprogress 100%\ndone\n"), 30)
	v.finishOutput()
	want := []string{"progress 100%", "done"}
	if strings.Join(v.doc.Plain, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q", v.doc.Plain)
	}
}
