package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// sendBurst feeds keys the way bubbletea does for pasted text on Windows:
// one after the other without delay. The returned commands are run after
// all keys, like the tick that fires once the window is over.
func sendBurst(t *testing.T, m *Model, keys ...tea.KeyMsg) {
	t.Helper()
	var cmds []tea.Cmd
	for _, k := range keys {
		_, cmd := m.Update(k)
		cmds = append(cmds, cmd)
	}
	for _, c := range cmds {
		drive(t, m, c)
	}
}

func runes(s string) []tea.KeyMsg {
	var out []tea.KeyMsg
	for _, r := range s {
		if r == '\r' {
			out = append(out, tea.KeyMsg{Type: tea.KeyEnter})
			continue
		}
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return out
}

// Pasted text in the panes runs nothing: not ':' (run prompt), not the
// Enter after it, not 'q'.
func TestPasteGuard(t *testing.T) {
	m, local := setup(t)
	m.keyWindow = 20 * time.Millisecond
	os.WriteFile(filepath.Join(local, "a.txt"), nil, 0o644)

	sendBurst(t, m, runes(`C:\Users\x`+"\rq")...)
	if m.mode != modeNormal || !m.statusErr {
		t.Fatalf("paste not ignored: mode %v, status %q", m.mode, m.status)
	}

	// one line, here with the line break of a copied line, is a path: it goes
	// into the field on the server side, nothing runs
	time.Sleep(burstQuiet + 10*time.Millisecond)
	sendBurst(t, m, runes("/home/demo/project/data\r")...)
	if m.mode != modePath || m.path.pane != 1 || m.input.Value() != "/home/demo/project/data" {
		t.Fatalf("pasted path: mode %v, field %q", m.mode, m.input.Value())
	}
	press(t, m, "esc", "tab")

	// a single key after the paste has settled works
	time.Sleep(burstQuiet + 10*time.Millisecond)
	sendBurst(t, m, runes(":")...)
	if m.mode != modeInput {
		t.Errorf("typed ':' did not open the run prompt, mode %v", m.mode)
	}
	press(t, m, "esc")

	// a held arrow key that arrives in a bunch still moves
	time.Sleep(burstQuiet + 10*time.Millisecond)
	p := m.panes[0]
	p.cursor = 0
	down := tea.KeyMsg{Type: tea.KeyDown}
	sendBurst(t, m, down, down)
	if p.cursor != 2 && p.cursor != len(p.entries)-1 {
		t.Errorf("repeated ↓ moved to %d", p.cursor)
	}
}
