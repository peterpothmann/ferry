package ui

import (
	"strings"
	"testing"
)

func TestJumpWhileTyping(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab") // server pane: .., data/, config.json, model.py, README.md, run.sh, slurm-4711.out
	p := m.panes[1]
	start := p.cursor

	press(t, m, "/", "r")
	if m.mode != modeJump || p.currentName() != "README.md" {
		t.Fatalf("r: mode %v cursor %q", m.mode, p.currentName())
	}
	press(t, m, "u")
	if p.currentName() != "run.sh" {
		t.Fatalf("ru: cursor %q", p.currentName())
	}
	press(t, m, "backspace", "down")
	if p.currentName() != "run.sh" {
		t.Fatalf("r + down: cursor %q", p.currentName())
	}
	press(t, m, "down") // wraps around
	if p.currentName() != "README.md" {
		t.Fatalf("wrap: cursor %q", p.currentName())
	}
	press(t, m, "esc")
	if m.mode != modeNormal || p.cursor != start {
		t.Fatalf("esc: mode %v cursor %d, want %d", m.mode, p.cursor, start)
	}

	// no name starts with "4711": the first that contains it
	press(t, m, "/")
	typeText(t, m, "4711")
	press(t, m, "enter")
	if m.mode != modeNormal || p.currentName() != "slurm-4711.out" {
		t.Fatalf("contains: mode %v cursor %q", m.mode, p.currentName())
	}

	press(t, m, "/")
	typeText(t, m, "zzz")
	if p.currentName() != "slurm-4711.out" || !strings.Contains(m.View(), "no name contains") {
		t.Errorf("miss: cursor %q view:\n%s", p.currentName(), m.View())
	}
	press(t, m, "esc")
}
