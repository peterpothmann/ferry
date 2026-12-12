package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/autosync"
	"ferry/internal/config"
	"ferry/internal/demo"
)

func setupLinks(t *testing.T, links ...config.Link) (*Model, string) {
	t.Helper()
	return setupWith(t, func(cfg *config.Config, o *Options) {
		o.AutoSync = true
		cfg.WatchLocalSeconds, cfg.WatchRemoteSeconds = 1, 1
		cfg.Links = links
	})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCreateChangeAndRemoveLink(t *testing.T) {
	m, local := setupLinks(t)
	os.WriteFile(filepath.Join(local, "notes.txt"), []byte("hi"), 0o644)

	press(t, m, "ctrl+l")
	if m.mode != modeLinks || !strings.Contains(m.View(), "No links yet") {
		t.Fatalf("mode %v view:\n%s", m.mode, m.View())
	}
	press(t, m, "n")
	if m.mode != modeInput || m.input.Value() != "project" {
		t.Fatalf("mode %v, default name %q", m.mode, m.input.Value())
	}
	press(t, m, "enter", "u", "k") // name, direction up, keep deletions
	if m.mode != modeConfirm {
		t.Fatalf("no preview, mode %v status %q", m.mode, m.status)
	}
	for _, want := range []string{"mirror the local one", "1 new file(s) to the server"} {
		if !strings.Contains(m.confirmText, want) {
			t.Errorf("preview lacks %q:\n%s", want, m.confirmText)
		}
	}
	press(t, m, "y")
	if m.mode != modeLinks || len(m.cfg.Links) != 1 {
		t.Fatalf("mode %v links %+v status %q", m.mode, m.cfg.Links, m.status)
	}
	saved, _ := config.LoadFile(m.cfg.FilePath())
	if len(saved.Links) != 1 || saved.Links[0].Direction != "up" || saved.Links[0].Host != "demo" {
		t.Fatalf("saved links %+v", saved.Links)
	}
	if s := m.engine.States(); len(s) != 1 || s[0].Link.Name != "project" {
		t.Fatalf("engine states %+v", s)
	}
	if v := m.View(); !strings.Contains(v, "project") || !strings.Contains(v, "→") {
		t.Errorf("view:\n%s", v)
	}

	// the same directories cannot be linked twice
	press(t, m, "n")
	if !m.statusErr || !strings.Contains(m.status, "overlap") {
		t.Errorf("status %q", m.status)
	}

	// deletions on: preview again, then saved
	press(t, m, "x")
	if m.mode != modeConfirm {
		t.Fatalf("no preview for deletions, status %q", m.status)
	}
	press(t, m, "y")
	if !m.cfg.Links[0].Delete {
		t.Error("deletions not switched on")
	}
	press(t, m, "space")
	if !m.cfg.Links[0].Paused || m.engine.States()[0].Phase != autosync.Paused {
		t.Errorf("not paused: %+v", m.engine.States()[0])
	}
	press(t, m, "d", "y")
	if len(m.cfg.Links) != 0 || len(m.engine.States()) != 0 {
		t.Errorf("not removed: %+v", m.cfg.Links)
	}
	press(t, m, "esc")
	if m.mode != modeNormal || m.linksOpen {
		t.Errorf("mode %v", m.mode)
	}
}

func TestCompareHoldsLink(t *testing.T) {
	m, local := setupLinks(t)
	m.cfg.Links = []config.Link{{Name: "p", Host: "demo", Local: local, Remote: demo.Home + "/project", Direction: "both"}}
	m.applyLinks()
	eventually(t, "link running", func() bool {
		ph := m.engine.States()[0].Phase
		return ph == autosync.Idle
	})
	press(t, m, "s")
	if m.mode != modeSync || !strings.Contains(m.status, "on hold") {
		t.Fatalf("mode %v status %q", m.mode, m.status)
	}
	m.engine.SyncNow("p")
	eventually(t, "hold", func() bool { return m.engine.States()[0].Phase == autosync.Held })
	press(t, m, "esc")
	m.engine.SyncNow("p")
	eventually(t, "running again", func() bool { return m.engine.States()[0].Phase != autosync.Held })
}

func TestLinkSummaryInStatusLine(t *testing.T) {
	m, local := setupLinks(t)
	m.cfg.Links = []config.Link{{Name: "bad", Host: "demo", Local: local, Remote: "relative/path", Direction: "up"}}
	m.applyLinks()
	if v := m.View(); !strings.Contains(v, "1 link error") {
		t.Errorf("view:\n%s", v)
	}
}

// A pane inside a linked directory shows the state of its link in the title.
func TestPaneShowsLinkState(t *testing.T) {
	m, local := setupLinks(t)
	m.cfg.Links = []config.Link{{Name: "proj", Host: "demo", Local: local, Remote: demo.Home + "/project", Direction: "up"}}
	m.applyLinks()
	eventually(t, "first sync", func() bool {
		s := m.engine.States()[0]
		return s.Phase == autosync.Idle && !s.LastSync.IsZero()
	})
	title := func(i int) string { // line 0 is the frame
		return strings.Split(m.panes[i].render(100, 10, true, m.linkBadge(i)), "\n")[1]
	}
	for i := range m.panes {
		if got := title(i); !strings.Contains(got, "⇅ proj ✓") {
			t.Errorf("pane %d title: %q", i, got)
		}
	}
	if got := m.linkBadge(1); strings.Contains(got, "↔") {
		t.Errorf("both panes in the link, still a hint: %q", got)
	}

	// the local pane elsewhere: the server pane names the linked local directory
	other := t.TempDir()
	m.panes[0].cwd = other
	if got := m.linkBadge(1); !strings.Contains(got, "↔") || !strings.Contains(got, filepath.Base(local)) {
		t.Errorf("no hint to the local directory: %q", got)
	}
	if got := m.linkBadge(0); got != "" {
		t.Errorf("badge in a directory outside the link: %q", got)
	}
	m.panes[0].cwd = local

	// outside the linked directories nothing is shown
	m.panes[1].cwd = demo.Home
	if got := m.linkBadge(1); got != "" {
		t.Errorf("badge outside the link: %q", got)
	}
}

// The pane outside a link names the next directory on the way into it, and
// = takes it there.
func TestPaneShowsWayIntoLink(t *testing.T) {
	m, local := setupLinks(t)
	m.cfg.Links = []config.Link{{Name: "proj", Host: "demo", Local: local, Remote: demo.Home + "/project", Direction: "up"}}
	m.applyLinks()
	eventually(t, "link running", func() bool { return m.engine.States()[0].Phase == autosync.Idle })
	drive(t, m, m.load(1, demo.Home+"/project/data", ""))

	// one level above the linked directory: open it
	drive(t, m, m.load(0, filepath.Dir(local), ""))
	if got := m.paneBadge(0); !strings.Contains(got, "next "+filepath.Base(local)+"/") || !strings.Contains(got, "= jumps") {
		t.Errorf("above the link: %q", got)
	}
	// next to it: go up first
	sibling := filepath.Join(filepath.Dir(local), "elsewhere")
	os.Mkdir(sibling, 0o755)
	drive(t, m, m.load(0, sibling, ""))
	if got := m.paneBadge(0); !strings.Contains(got, "next ..") {
		t.Errorf("next to the link: %q", got)
	}
	// = in the outside pane follows the other side into the matching directory
	os.Mkdir(filepath.Join(local, "data"), 0o755)
	m.active = 0
	press(t, m, "=")
	if want := filepath.Join(local, "data"); m.panes[0].cwd != want || m.active != 0 {
		t.Fatalf("= led to %s (active %d), want %s", m.panes[0].cwd, m.active, want)
	}
	if got := m.paneBadge(0); strings.Contains(got, "jumps") {
		t.Errorf("inside the link, still a way: %q", got)
	}

	// the matching directory exists only on the server: = stops at the
	// nearest local directory above it
	drive(t, m, m.load(0, sibling, ""))
	drive(t, m, m.load(1, demo.Home+"/project/data", ""))
	os.RemoveAll(filepath.Join(local, "data"))
	press(t, m, "=")
	if m.panes[0].cwd != local || m.statusErr {
		t.Errorf("= without the directory: %s, status %q", m.panes[0].cwd, m.status)
	}
}
