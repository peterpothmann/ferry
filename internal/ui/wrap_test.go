package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ferry/internal/config"

	"github.com/charmbracelet/x/ansi"
)

func TestWrapStarts(t *testing.T) {
	for _, c := range []struct {
		s    string
		w    int
		want []int
	}{
		{"", 10, []int{0}},
		{"aa bb", 10, []int{0}},
		{"aaaa bbbb cccc", 9, []int{0, 10}},  // the space at the row end is dropped
		{"aaaa bbbb cccc", 12, []int{0, 10}}, // break after the last space
		{"abcdefghij", 4, []int{0, 4, 8}},    // no space: inside the word
		{"ab ", 2, []int{0}},                 // a dropped space at the end adds no row
		{"日本語です", 4, []int{0, 4, 8}},         // wide runes
	} {
		if got := wrapStarts(c.s, c.w); !slices.Equal(got, c.want) {
			t.Errorf("wrapStarts(%q, %d) = %v, want %v", c.s, c.w, got, c.want)
		}
	}
}

func TestEditorSegs(t *testing.T) {
	for _, c := range []struct {
		line string
		w    int
		want []seg
	}{
		{"short", 10, []seg{{0, 0}}},
		{"aaaa bbbb cccc", 9, []seg{{0, 0}, {9, 9}}},    // the space starts the next row
		{"aaaa bbbb cccc", 12, []seg{{0, 0}, {10, 10}}}, // break after the last space
		{"abcdefgh", 4, []seg{{0, 0}, {4, 4}, {8, 8}}},  // the cursor after h gets a row
		{"\tab", 4, []seg{{0, 0}, {1, 4}}},              // a tab is 4 columns wide
	} {
		ed := newTextEditor(c.line)
		if got := ed.segs(0, c.w); !slices.Equal(got, c.want) {
			t.Errorf("segs(%q, %d) = %v, want %v", c.line, c.w, got, c.want)
		}
	}
}

// longLines writes a file whose first line is much wider than the screen.
func longLines(t *testing.T, local string) string {
	t.Helper()
	text := strings.Repeat("ferry ", 60) + "END\nshort\n" + strings.Repeat("line\n", 50)
	if err := os.WriteFile(filepath.Join(local, "long.txt"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return text
}

func checkWidth(t *testing.T, view string, w int) {
	t.Helper()
	for i, l := range strings.Split(view, "\n") {
		if n := ansi.StringWidth(l); n > w {
			t.Errorf("row %d is %d wide: %q", i, n, ansi.Strip(l))
		}
	}
}

func TestViewerWrap(t *testing.T) {
	m, local := setup(t)
	longLines(t, local)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("long.txt")
	press(t, m, "o")
	if m.viewer == nil || m.viewer.loading {
		t.Fatalf("viewer not open, status %q", m.status)
	}
	if strings.Contains(m.View(), "END") {
		t.Fatal("END visible without wrapping")
	}
	press(t, m, "w")
	view := m.View()
	if !m.wrap || !strings.Contains(view, "END") || !strings.Contains(view, "short") {
		t.Fatalf("wrapped view lacks the end of line 1:\n%s", ansi.Strip(view))
	}
	checkWidth(t, view, m.width)

	// scrolling counts screen rows: one row down stays in line 1
	press(t, m, "down")
	if v := m.viewer; v.y != 0 || v.sub != 1 {
		t.Errorf("after ↓: line %d row %d", v.y, v.sub)
	}
	press(t, m, "G")
	if v := m.viewer; !v.atEnd(m.height) || !strings.Contains(m.View(), "lines ") {
		t.Errorf("G: line %d row %d", v.y, v.sub)
	}
	press(t, m, "g", "w")
	if m.wrap || strings.Contains(m.View(), "END") {
		t.Error("w did not switch wrapping off")
	}
}

func TestEditorWrap(t *testing.T) {
	m, local := setupWith(t, func(cfg *config.Config, _ *Options) { cfg.Wrap = true })
	text := longLines(t, local)
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("long.txt")
	press(t, m, "o", "e")
	if m.mode != modeEditor {
		t.Fatalf("mode %v status %q", m.mode, m.status)
	}
	view := m.View()
	if !strings.Contains(view, "END") {
		t.Fatalf("config wrap = true: line 1 not wrapped:\n%s", ansi.Strip(view))
	}
	checkWidth(t, view, m.width)

	// ↓ goes to the next row of the same line, at the same column
	press(t, m, "down")
	ed := m.editor
	if ed.row != 0 || ed.col == 0 {
		t.Errorf("after ↓: line %d column %d", ed.row, ed.col)
	}
	typeText(t, m, "X")
	if got := ed.content(); strings.Replace(got, "X", "", 1) != text {
		t.Errorf("typed into the wrong place: %q", got[:80])
	}

	// the cursor stays in view at the end of the file
	press(t, m, "ctrl+end")
	if !strings.Contains(m.View(), "line 53/53") {
		t.Errorf("last line not in view:\n%s", ansi.Strip(m.View()))
	}
	press(t, m, "alt+z")
	if m.wrap || strings.Contains(m.View(), "END") {
		t.Error("Alt+z did not switch wrapping off")
	}
}
