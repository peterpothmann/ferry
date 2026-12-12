package ui

import (
	"strings"
	"testing"

	"ferry/internal/config"

	"github.com/charmbracelet/lipgloss"
)

func TestKeysSwapSortAndSync(t *testing.T) {
	m, _ := setupWith(t, func(cfg *config.Config, o *Options) {
		cfg.Keys = map[string]string{"sort": "s", "sync": "w"}
	})
	if m.statusErr {
		t.Fatalf("status error: %s", m.status)
	}
	press(t, m, "s")
	if m.mode != modeMenu || !strings.HasPrefix(m.menu.title, "Sort") {
		t.Fatalf("s should open the sort menu, mode %v", m.mode)
	}
	press(t, m, "esc", "u")
	if m.mode != modeNormal {
		t.Fatalf("u should do nothing now, mode %v", m.mode)
	}
	// help and the status line show the new keys
	press(t, m, "?")
	if v := m.View(); !strings.Contains(v, "w ") || !strings.Contains(v, "compare both directories") {
		t.Fatalf("help:\n%s", v)
	}
	press(t, m, "esc")
	if got := m.keys.helpKeys("u"); got != "s" {
		t.Errorf("label of sort = %q, want s", got)
	}
	if got := m.keys.helpKeys("d Del"); got != "d Del" {
		t.Errorf("unchanged action label = %q", got)
	}
}

func TestKeysProblemsAreReported(t *testing.T) {
	for cfg, want := range map[string]string{
		"nosuch=x": `unknown action "nosuch"`,
		"copy=j":   `"j" is a fixed key`,
		"copy=m":   `"m" is the key of move`,
	} {
		name, keys, _ := strings.Cut(cfg, "=")
		_, err := newKeymap(map[string]string{name: keys})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", cfg, err, want)
		}
	}
	// with the full table in the file, taking a key that another action
	// still lists is reported for that action
	full := map[string]string{}
	fillKeys(&full)
	full["sort"] = "s"
	if _, err := newKeymap(full); err == nil || !strings.Contains(err.Error(), `sync: "s" is already given to sort`) {
		t.Errorf("full table conflict: %v", err)
	}
	full["sync"] = "w"
	if _, err := newKeymap(full); err != nil {
		t.Errorf("full table swap: %v", err)
	}

	km, err := newKeymap(map[string]string{"delete": "x ctrl+d", "run": "space"})
	if err == nil || !strings.Contains(err.Error(), "fixed key") {
		t.Fatalf("space is fixed: %v", err)
	}
	if s, ok := km.translate("ctrl+d"); !ok || s != "d" {
		t.Errorf("ctrl+d → %q %v", s, ok)
	}
	if _, ok := km.translate("delete"); ok {
		t.Error("Del still deletes although delete has other keys")
	}
	if got := km.helpKeys("d Del"); got != "x Ctrl+d" {
		t.Errorf("help label = %q", got)
	}
}

func TestThemeAndColors(t *testing.T) {
	t.Cleanup(func() { applyTheme("", nil) })
	if err := applyTheme("light", map[string]string{"dir": "#ff0000"}); err != nil {
		t.Fatal(err)
	}
	if got := dirStyle.GetForeground(); got != lipgloss.Color("#ff0000") {
		t.Errorf("dir = %v", got)
	}
	if got := cursorBgActive; got != lipgloss.Color(themes["light"]["cursor"]) {
		t.Errorf("cursor = %v", got)
	}
	err := applyTheme("pink", map[string]string{"dir": "blue", "nosuch": "1"})
	for _, want := range []string{`theme "pink"`, `"blue" is not a color`, `unknown color "nosuch"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err %v, want %q", err, want)
		}
	}
	if got := dirStyle.GetForeground(); got != lipgloss.Color(themes["dark"]["dir"]) {
		t.Errorf("a bad theme should fall back to dark, dir = %v", got)
	}
}

// A config of an older ferry lists every action with its old default keys:
// those get the new defaults, keys the user chose stay, gone actions go.
func TestOldDefaultKeysMigrate(t *testing.T) {
	keys := map[string]string{"jobs": "J", "find": "F", "run": ": !", "trash": "X",
		"copy_entry_path": "Y", "save_bookmark": "B", "sort": "u"}
	if !fillKeys(&keys) {
		t.Fatal("nothing changed")
	}
	want := map[string]string{"jobs": "ctrl+b", "find": "ctrl+f", "run": ":", "trash": "X", "sort": "u", "copy_path": "y"}
	for k, v := range want {
		if keys[k] != v {
			t.Errorf("%s = %q, want %q", k, keys[k], v)
		}
	}
	for _, gone := range []string{"copy_entry_path", "save_bookmark", "copy_dir_path"} {
		if _, ok := keys[gone]; ok {
			t.Errorf("%s is still there", gone)
		}
	}
	if _, err := newKeymap(keys); err != nil {
		t.Errorf("keymap: %v", err)
	}
}
