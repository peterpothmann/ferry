package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// setConfigText replaces the text in the open editor.
func setConfigText(t *testing.T, m *Model, text string) {
	t.Helper()
	m.editor.lines = strings.Split(text, "\n")
	m.editor.row, m.editor.col = 0, 0
	m.editor.changed()
}

func TestSettingsEditAppliesAtOnce(t *testing.T) {
	m, _ := setup(t)
	t.Cleanup(func() { applyTheme("", nil) })
	path := m.cfg.FilePath()
	if _, err := os.Stat(path); err == nil {
		t.Fatal("test config exists before ,")
	}
	press(t, m, ",")
	if m.mode != modeEditor || !m.isConfigFile(m.editor.fs, m.editor.path) {
		t.Fatalf(", did not open the config: mode %v, status %q", m.mode, m.status)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the config file was not created: %v", err)
	}

	text := strings.Join(m.editor.lines, "\n")
	// every action is in the file with its keys, ready to change
	for _, a := range paneActions {
		if want := a.name + ` = "` + strings.Join(a.keys, " ") + `"`; !strings.Contains(text, want) {
			t.Fatalf("the config lacks %s:\n%s", want, text)
		}
	}
	text = strings.Replace(text, "show_hidden = false", "show_hidden = true\ntheme = \"light\"", 1)
	text = strings.Replace(text, `sort = "u"`, `sort = "s"`, 1)
	text = strings.Replace(text, `sync = "s"`, `sync = "w"`, 1)
	setConfigText(t, m, text)
	press(t, m, "ctrl+s")
	if m.statusErr || !strings.Contains(m.status, "settings applied") {
		t.Fatalf("status %q", m.status)
	}
	if m.cfg.Theme != "light" || cursorBgActive != lipgloss.Color(themes["light"]["cursor"]) {
		t.Errorf("theme not applied: %q", m.cfg.Theme)
	}
	if !m.panes[0].showHidden {
		t.Error("show_hidden not applied to the panes")
	}
	if s, ok := m.keys.translate("s"); !ok || s != "u" {
		t.Errorf("keys not applied: s → %q", s)
	}

	// a typing error and a broken file are reported, the settings stay
	setConfigText(t, m, text+"\nthem = \"dark\"\n")
	press(t, m, "ctrl+s")
	if !m.statusErr || !strings.Contains(m.status, "them") {
		t.Errorf("unknown name not reported: %q", m.status)
	}
	setConfigText(t, m, "theme = \"dark")
	press(t, m, "ctrl+s")
	if !m.statusErr || !strings.Contains(m.status, "not applied") || m.cfg.Theme != "light" {
		t.Errorf("broken file: status %q, theme %q", m.status, m.cfg.Theme)
	}

	// Esc closes the editor, back in the panes
	setConfigText(t, m, text)
	press(t, m, "ctrl+s", "esc")
	if m.mode != modeNormal || m.editor != nil {
		t.Fatalf("Esc: mode %v", m.mode)
	}

	// a change made in another editor survives , and is applied
	other := strings.Replace(text, `theme = "light"`, `theme = "dark"`, 1)
	if err := os.WriteFile(path, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	press(t, m, ",")
	if got := strings.Join(m.editor.lines, "\n"); !strings.Contains(got, `theme = "dark"`) || m.cfg.Theme != "dark" {
		t.Fatalf(", overwrote the change from another editor: theme %q", m.cfg.Theme)
	}
}
