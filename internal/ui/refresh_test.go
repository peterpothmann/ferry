package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"
)

// refresh sends the tick and lets the reads finish. The panes are due again
// right away.
func refresh(t *testing.T, m *Model) {
	t.Helper()
	m.lastRefresh = [2]time.Time{}
	_, cmd := m.Update(refreshTickMsg{})
	drive(t, m, cmd)
}

func TestPanesFollowTheirDirectories(t *testing.T) {
	m, local := setup(t)
	writeFile(t, filepath.Join(local, "a.txt"), "a")
	writeFile(t, filepath.Join(local, "b.txt"), "b")
	press(t, m, "ctrl+r")
	m.panes[0].rebuild("b.txt")
	press(t, m, "space") // mark b.txt, the cursor moves on
	m.panes[0].rebuild("b.txt")
	cursor := m.panes[0].cursor

	// new file, changed size and a deleted file show up on their own
	writeFile(t, filepath.Join(local, "0new.txt"), "n")
	writeFile(t, filepath.Join(local, "a.txt"), "longer")
	refresh(t, m)
	names := map[string]int64{}
	for _, e := range m.panes[0].entries {
		names[e.Name] = e.Size
	}
	if _, ok := names["0new.txt"]; !ok || names["a.txt"] != 6 {
		t.Fatalf("listing not refreshed: %v", names)
	}
	if m.panes[0].currentName() != "b.txt" || m.panes[0].cursor != cursor+1 || !m.panes[0].selected["b.txt"] {
		t.Errorf("cursor on %q (index %d, was %d), marked %v", m.panes[0].currentName(), m.panes[0].cursor, cursor, m.panes[0].selected)
	}
	os.Remove(filepath.Join(local, "a.txt"))
	refresh(t, m)
	for _, e := range m.panes[0].entries {
		if e.Name == "a.txt" {
			t.Fatal("deleted file still listed")
		}
	}

	// the server side follows as well
	writeRemote(t, m, demo.Home+"/project/fresh.txt", "x")
	refresh(t, m)
	found := false
	for _, e := range m.panes[1].entries {
		found = found || e.Name == "fresh.txt"
	}
	if !found {
		t.Error("server file not listed")
	}
}

func TestRefreshWaitsForDialogsAndKeepsListingWhenUnchanged(t *testing.T) {
	m, local := setup(t)
	writeFile(t, filepath.Join(local, "a.txt"), "a")
	press(t, m, "ctrl+r")

	// nothing changed: the entries are not replaced
	before := &m.panes[0].all[0]
	refresh(t, m)
	if &m.panes[0].all[0] != before {
		t.Error("an unchanged listing was replaced")
	}

	// while a dialog is open nothing is read
	press(t, m, "n") // new directory: input mode
	if m.mode == modeNormal {
		t.Fatalf("mode %v", m.mode)
	}
	writeFile(t, filepath.Join(local, "z.txt"), "z")
	refresh(t, m)
	for _, e := range m.panes[0].entries {
		if e.Name == "z.txt" {
			t.Fatal("listing refreshed behind a dialog")
		}
	}
	press(t, m, "esc")
	refresh(t, m)
	found := false
	for _, e := range m.panes[0].entries {
		found = found || e.Name == "z.txt"
	}
	if !found {
		t.Error("listing not refreshed after the dialog")
	}
}

func TestRefreshCanBeSwitchedOff(t *testing.T) {
	m, local := setupWith(t, func(cfg *config.Config, o *Options) { cfg.AutoRefresh = false })
	press(t, m, "ctrl+r")
	writeFile(t, filepath.Join(local, "late.txt"), "x")
	refresh(t, m)
	for _, e := range m.panes[0].entries {
		if e.Name == "late.txt" {
			t.Fatal("auto_refresh = false still reloads")
		}
	}
	press(t, m, "ctrl+r")
	found := false
	for _, e := range m.panes[0].entries {
		found = found || e.Name == "late.txt"
	}
	if !found {
		t.Error("Ctrl+r does not reload")
	}
}

func TestRefreshUsesConfiguredInterval(t *testing.T) {
	m, local := setupWith(t, func(cfg *config.Config, o *Options) { cfg.RefreshLocalSeconds = 60 })
	press(t, m, "ctrl+r")
	m.lastRefresh[0] = time.Now() // read a moment ago
	writeFile(t, filepath.Join(local, "soon.txt"), "x")
	_, cmd := m.Update(refreshTickMsg{})
	drive(t, m, cmd)
	for _, e := range m.panes[0].entries {
		if e.Name == "soon.txt" {
			t.Fatal("read again before refresh_local_seconds passed")
		}
	}
	m.lastRefresh[0] = time.Now().Add(-61 * time.Second)
	_, cmd = m.Update(refreshTickMsg{})
	drive(t, m, cmd)
	found := false
	for _, e := range m.panes[0].entries {
		found = found || e.Name == "soon.txt"
	}
	if !found {
		t.Error("not read after the interval")
	}
}
