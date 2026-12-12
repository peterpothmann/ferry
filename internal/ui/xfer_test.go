package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// startCopy presses c on the remote run.sh and starts the transfer, but does
// not wait for it. It returns the command that waits for the transfer.
func startCopy(t *testing.T, m *Model) func() {
	t.Helper()
	press(t, m, "tab")
	for m.panes[1].currentName() != "run.sh" {
		press(t, m, "j")
	}
	_, cmd := m.Update(key("c"))
	msg := cmd() // the plan: no conflicts, so the copy starts at once
	if _, ok := msg.(transferPlanMsg); !ok {
		t.Fatalf("c gave %T, want transferPlanMsg", msg)
	}
	_, wait := m.Update(msg)
	return func() { drive(t, m, wait) }
}

func TestCopyRunsInTheBackground(t *testing.T) {
	m, local := setup(t)
	finish := startCopy(t, m)

	if m.mode != modeNormal || len(m.xfers) != 1 {
		t.Fatalf("mode %v, %d transfers: the copy should run in the background", m.mode, len(m.xfers))
	}
	if !strings.Contains(m.View(), "copy") || !strings.Contains(m.status, "in the background") {
		t.Fatalf("no progress in the status line: %q", m.status)
	}
	// the panes stay usable
	press(t, m, "k")
	if m.panes[1].currentName() == "run.sh" {
		t.Fatal("cursor did not move while the copy runs")
	}

	// T lists it, Esc goes back and it keeps running
	press(t, m, "ctrl+p")
	if m.mode != modeTransfer || !strings.Contains(m.View(), "Transfers (1)") {
		t.Fatalf("T: mode %v\n%s", m.mode, m.View())
	}
	press(t, m, "esc")
	if m.mode != modeNormal || len(m.xfers) != 1 {
		t.Fatalf("Esc in the list: mode %v, %d transfers", m.mode, len(m.xfers))
	}

	// q asks while it runs
	_, cmd := m.Update(key("q"))
	if cmd != nil || m.mode != modeConfirm || !strings.Contains(m.View(), "still running") {
		t.Fatalf("q with a running transfer: mode %v", m.mode)
	}
	press(t, m, "esc")

	finish()
	if len(m.xfers) != 0 {
		t.Fatalf("%d transfers left", len(m.xfers))
	}
	if _, err := os.Stat(filepath.Join(local, "run.sh")); err != nil {
		t.Fatalf("not copied: %v (status %q)", err, m.status)
	}
	if !strings.Contains(m.status, "✓ 1 file") {
		t.Errorf("status = %q", m.status)
	}
	press(t, m, "ctrl+p")
	if m.mode != modeNormal || !strings.Contains(m.status, "no transfer") {
		t.Errorf("T without transfers: mode %v, status %q", m.mode, m.status)
	}
}

func TestCancelTransferFromTheList(t *testing.T) {
	m, _ := setup(t)
	finish := startCopy(t, m)
	press(t, m, "ctrl+p", "x")
	if !m.xfers[0].stopping {
		t.Fatal("x did not cancel")
	}
	finish() // cancelled, or done if it was faster than x
	if len(m.xfers) != 0 {
		t.Fatalf("%d transfers left", len(m.xfers))
	}
	if !strings.Contains(m.status, "cancelled") && !strings.Contains(m.status, "✓") {
		t.Errorf("status = %q", m.status)
	}
	if !strings.Contains(m.View(), "all transfers have ended") {
		t.Errorf("the open list does not say that all ended:\n%s", m.View())
	}
}
