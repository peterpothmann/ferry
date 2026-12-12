package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"ferry/internal/config"
	"ferry/internal/fsys"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
)

// , opens the config file in the editor of ferry. Each Ctrl+s reads it again
// and applies it at once: colors, keys, sort orders, hidden files, links,
// bookmarks and all other values. A file that cannot be read keeps the
// settings as they were and says why.

// applySettings applies the parts of the config that are copied into the
// UI when it starts. It returns the problems it found.
func (m *Model) applySettings() []string {
	var problems []string
	fillKeys(&m.cfg.Keys) // the next save writes all actions into the file
	km, err := newKeymap(m.cfg.Keys)
	m.keys = km
	if err != nil {
		problems = append(problems, err.Error())
	}
	fillShellKeys(&m.cfg.ShellKeys)
	sk, err := shell.ParseKeys(m.cfg.ShellKeys)
	m.shellKeys = sk
	if err != nil {
		problems = append(problems, err.Error())
	}
	if err := applyTheme(m.cfg.Theme, m.cfg.Colors); err != nil {
		problems = append(problems, err.Error())
	}
	if u := m.cfg.Unknown(); len(u) > 0 {
		problems = append(problems, "config: unknown names "+strings.Join(u, ", "))
	}
	return problems
}

func (m *Model) isConfigFile(f fsys.FS, p string) bool {
	if f.IsRemote() {
		return false
	}
	return strings.EqualFold(filepath.Clean(p), filepath.Clean(m.cfg.FilePath()))
}

// openSettings opens the config file in the editor. It reads the file first,
// so changes made in another editor are not overwritten, and writes it if
// it does not exist yet or lacks actions in [keys], so all of them are there
// to change.
func (m *Model) openSettings() tea.Cmd {
	p := m.cfg.FilePath()
	if p == "" {
		m.setErr(errors.New("this ferry has no config file"))
		return nil
	}
	_, statErr := os.Stat(p)
	nc, err := config.LoadFile(p)
	if err != nil { // broken: open it as it is, so it can be fixed
		m.setStatus("the config has an error, fix it and save with Ctrl+s")
		return loadEditor(fsys.NewLocal(), p)
	}
	addedKeys := fillKeys(&nc.Keys)
	addedShellKeys := fillShellKeys(&nc.ShellKeys)
	if addedKeys || addedShellKeys || errors.Is(statErr, fs.ErrNotExist) {
		if err := nc.Save(); err != nil {
			m.setErr(fmt.Errorf("writing the config file: %w", err))
			return nil
		}
	}
	m.adoptConfig(nc)
	m.setStatus("loading the config …")
	return loadEditor(fsys.NewLocal(), p)
}

// adoptConfig makes nc the config of ferry and applies it.
func (m *Model) adoptConfig(nc *config.Config) []string {
	hidden, wrap := m.cfg.ShowHidden, m.cfg.Wrap
	*m.cfg = *nc // the links engine and the rest keep the same pointer
	problems := m.applySettings()
	if nc.Wrap != wrap {
		m.wrap = nc.Wrap
	}
	for _, p := range m.panes {
		if nc.ShowHidden != hidden {
			p.showHidden = nc.ShowHidden
		}
		p.rebuild(p.currentName())
	}
	m.applyLinks()
	return problems
}

// reloadSettings reads the saved config file and applies it. The status
// line already says "saved …", the result is added to it.
func (m *Model) reloadSettings() {
	saved := m.status
	nc, err := config.LoadFile(m.cfg.FilePath())
	if err != nil {
		m.setErr(fmt.Errorf("saved, but the settings were not applied: %w", err))
		return
	}
	if problems := m.adoptConfig(nc); len(problems) > 0 {
		m.setErr(fmt.Errorf("saved, applied with problems: %s", strings.Join(problems, " · ")))
		return
	}
	m.setStatus(saved + " · settings applied")
}

// fillShellKeys adds the keys inside a shell that the config does not list
// yet, so the file shows all of them. It reports whether it added one.
func fillShellKeys(keys *map[string]string) bool {
	if *keys == nil {
		*keys = map[string]string{}
	}
	added := false
	for name, def := range shell.DefaultKeyNames {
		if _, ok := (*keys)[name]; !ok {
			(*keys)[name] = def
			added = true
		}
	}
	return added
}
