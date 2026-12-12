package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A Markdown file opens rendered: no "#" before the heading, "•" for the
// list. m shows the source and back, a narrower terminal wraps again.
func TestViewerRendersMarkdown(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab")
	m.panes[1].rebuild("README.md")
	press(t, m, "o")
	v := m.viewer
	plain := strings.Join(v.doc.Plain, "\n")
	if v.doc.Kind != "Markdown" || strings.Contains(plain, "# Demo") || !strings.Contains(plain, "Demo project") ||
		!strings.Contains(plain, "•") || !strings.Contains(plain, "run.sh") {
		t.Fatalf("not rendered (%s):\n%s", v.doc.Kind, plain)
	}
	for _, l := range v.doc.Plain {
		if strings.HasSuffix(l, " ") {
			t.Errorf("line ends with spaces: %q", l)
		}
	}
	if !strings.Contains(m.View(), "m source") {
		t.Errorf("the title does not say how to see the source:\n%s", m.View())
	}

	press(t, m, "m")
	if v.doc.Plain[0] != "# Demo project" || !v.source {
		t.Fatalf("m: %q", v.doc.Plain[0])
	}
	press(t, m, "m")
	if v.doc.Kind != "Markdown" {
		t.Fatalf("m again: %s", v.doc.Kind)
	}

	_, cmd := m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	drive(t, m, cmd)
	if v.mdWidth != 52 || v.doc.Kind != "Markdown" {
		t.Errorf("after resize: width %d, kind %s", v.mdWidth, v.doc.Kind)
	}
}
