package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/config"
	"ferry/internal/fsys"
	"ferry/internal/shell"
)

// setupLocal starts ferry like "ferry" without a host: both sides local.
func setupLocal(t *testing.T, bookmarks ...config.Bookmark) *Model {
	t.Helper()
	m, _ := setupWith(t, func(cfg *config.Config, o *Options) {
		cfg.Bookmarks = bookmarks
		o.Host = config.LocalHost
		o.Remote = fsys.NewLocal()
		o.LocalDir, o.RemoteDir = "", ""
		o.Runners = [2]shell.Runner{shell.NewLocal(nil), shell.NewLocal(nil)}
		o.AutoSync = true // ignored in the local mode
		o.LocalOnly = true
	})
	return m
}

func TestLocalModeStartsBothSidesInCwd(t *testing.T) {
	m := setupLocal(t)
	wd, _ := os.Getwd()
	if m.panes[0].cwd != wd || m.panes[1].cwd != wd {
		t.Errorf("start dirs %q / %q, want %q", m.panes[0].cwd, m.panes[1].cwd, wd)
	}
	if m.engine != nil {
		t.Error("links engine runs in the local mode")
	}
	lines := strings.Split(strings.TrimSpace(m.View()), "\n")
	if footer := lines[len(lines)-1]; strings.Contains(footer, "sync") || strings.Contains(footer, "links") {
		t.Errorf("footer offers sync: %s", footer)
	}
	press(t, m, "s")
	if m.mode != modeNormal || !m.statusErr {
		t.Errorf("s: mode %v, status %q", m.mode, m.status)
	}
}

// Bookmarks for every host hold server paths, the local mode shows only its own.
func TestLocalModeHasOwnBookmarks(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	m := setupLocal(t,
		config.Bookmark{Name: "server", Key: "1", Remote: "/work/user"},
		config.Bookmark{Name: "cluster", Key: "3", Host: "cluster", Local: a, Remote: "/work/user"},
		config.Bookmark{Name: "pair", Key: "2", Host: config.LocalHost, Local: a, Remote: b},
	)
	if got := m.cfg.BookmarksFor(m.host); len(got) != 1 || m.cfg.Bookmarks[got[0]].Name != "pair" {
		t.Fatalf("bookmarks for local: %v", got)
	}
	press(t, m, "1")
	if !m.statusErr {
		t.Errorf("key of a server bookmark worked: %q", m.status)
	}
	press(t, m, "2") // left side is active
	if m.panes[0].cwd != a {
		t.Fatalf("left = %q, want %q", m.panes[0].cwd, a)
	}
	os.Mkdir(filepath.Join(a, "sub"), 0o755)
	os.Mkdir(filepath.Join(b, "sub"), 0o755)
	press(t, m, "g")
	m.input.SetValue("sub")
	press(t, m, "enter")
	press(t, m, "=")
	if want := filepath.Join(b, "sub"); m.panes[1].cwd != want {
		t.Errorf("= opened %q, want %q", m.panes[1].cwd, want)
	}
}

func TestLocalModeCopiesBetweenSides(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(a, "notes.txt"), []byte("hi"), 0o644)
	m := setupLocal(t, config.Bookmark{Name: "pair", Key: "2", Host: config.LocalHost, Local: a, Remote: b})
	press(t, m, "2", "=", "tab") // right side to b, back to the left side
	for m.panes[0].currentName() != "notes.txt" {
		press(t, m, "j")
	}
	press(t, m, "c")
	if data, err := os.ReadFile(filepath.Join(b, "notes.txt")); err != nil || string(data) != "hi" {
		t.Errorf("copy: %q %v, status %q", data, err, m.status)
	}
}
