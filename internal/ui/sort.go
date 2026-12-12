package ui

import (
	"cmp"
	"fmt"
	"strings"

	"ferry/internal/config"
	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// Sorting of the file panes. u opens a menu with the four orders, choosing
// the current one again reverses it. A second question decides whether the
// order is for this directory only or for all directories. Both are saved in
// the config: sort is the order of all directories, dir_sort holds the
// directories with their own order. Directories always stay above the files,
// and ".." stays at the top.

const (
	sortName = "name"
	sortSize = "size"
	sortDate = "date"
	sortExt  = "ext"
)

// sortOrders lists the orders in menu order with their menu key.
var sortOrders = []struct{ by, key string }{
	{sortName, "n"},
	{sortSize, "s"},
	{sortDate, "d"},
	{sortExt, "e"},
}

// parseSort splits a config value like "-date" into the order and the
// reverse flag. Unknown orders become name.
func parseSort(spec string) (by string, rev bool) {
	rev = strings.HasPrefix(spec, "-")
	by = strings.TrimPrefix(spec, "-")
	switch by {
	case sortName, sortSize, sortDate, sortExt:
		return by, rev
	}
	return sortName, rev
}

func sortSpec(by string, rev bool) string {
	if rev {
		return "-" + by
	}
	return by
}

// sortLabel tells the order in words, e.g. "date, newest first". Size and
// date start with the largest and newest entry, name and extension with A.
func sortLabel(by string, rev bool) string {
	switch by {
	case sortSize:
		return map[bool]string{false: "size, largest first", true: "size, smallest first"}[rev]
	case sortDate:
		return map[bool]string{false: "date, newest first", true: "date, oldest first"}[rev]
	case sortExt:
		return map[bool]string{false: "extension, A–Z", true: "extension, Z–A"}[rev]
	}
	return map[bool]string{false: "name, A–Z", true: "name, Z–A"}[rev]
}

func specLabel(spec string) string { return sortLabel(parseSort(spec)) }

// ext is the lower case extension without the dot, "" for none. A leading
// dot (".bashrc") is not an extension.
func ext(name string) string {
	i := strings.LastIndex(name, ".")
	if i <= 0 {
		return ""
	}
	return strings.ToLower(name[i+1:])
}

// compareEntries orders two entries of one pane: directories first, then by
// the chosen key, ties by name A–Z. Directories have no extension, so the
// extension orders them by name. Their size is known only after Ctrl+u (dirSize),
// directories without one come after those with one and by name.
func compareEntries(a, b fsys.Entry, by string, rev bool, dirSize func(name string) (int64, bool)) int {
	if a.IsDir != b.IsDir {
		if a.IsDir {
			return -1
		}
		return 1
	}
	byName := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	if byName == 0 {
		byName = cmp.Compare(a.Name, b.Name)
	}
	c := 0
	switch by {
	case sortSize:
		switch {
		case !a.IsDir:
			c = -cmp.Compare(a.Size, b.Size) // largest first
		case dirSize != nil:
			sa, okA := dirSize(a.Name)
			sb, okB := dirSize(b.Name)
			switch {
			case okA && okB:
				c = -cmp.Compare(sa, sb)
			case okA != okB: // unknown sizes stay below, also in reverse
				if okA {
					return -1
				}
				return 1
			}
		}
	case sortDate:
		c = -a.ModTime.Compare(b.ModTime) // newest first
	case sortExt:
		if !a.IsDir {
			c = cmp.Compare(ext(a.Name), ext(b.Name))
		}
	default:
		c = byName
	}
	if rev {
		c = -c
	}
	if c == 0 && by != sortName {
		c = byName
	}
	return c
}

// sortHost is the host part of the dir_sort key of pane i. Local paths are
// the same whatever server ferry is connected to.
func (m *Model) sortHost(i int) string {
	if m.panes[i].fs.IsRemote() {
		return m.host
	}
	return config.LocalHost
}

// sortOf returns the order of directory dir in pane i and whether the
// directory has its own.
func (m *Model) sortOf(i int, dir string) (string, bool) {
	return m.cfg.SortFor(m.sortHost(i), dir)
}

// sortMenu opens the menu of u for the active pane.
func (m *Model) sortMenu() tea.Cmd {
	i := m.active
	dir := m.panes[i].cwd
	cur, own := m.sortOf(i, dir)
	curBy, curRev := parseSort(cur)
	items := make([]menuItem, 0, len(sortOrders)+1)
	cursor := 0
	for n, o := range sortOrders {
		spec := sortSpec(o.by, false)
		label := "  " + sortLabel(o.by, false)
		if o.by == curBy {
			spec = sortSpec(o.by, !curRev)
			label = "● " + sortLabel(o.by, curRev) + "  (again: " + sortLabel(o.by, !curRev) + ")"
			cursor = n
		}
		items = append(items, menuItem{key: o.key, label: label, run: func(m *Model) tea.Cmd {
			return m.sortScope(i, dir, spec)
		}})
	}
	if own {
		items = append(items, menuItem{key: "x", label: "  this directory: back to the order of all directories (" + specLabel(m.cfg.Sort) + ")",
			run: func(m *Model) tea.Cmd {
				delete(m.cfg.DirSort, config.DirSortKey(m.sortHost(i), dir))
				return m.saveSort("sorted like all directories: " + specLabel(m.cfg.Sort))
			}})
	}
	title := "Sort " + m.location(i)
	if own {
		title += " (own order)"
	}
	m.openMenu(title, items, -1)
	m.menu.cursor = cursor
	return nil
}

// sortScope asks whether spec is for directory dir of pane i only or for all
// directories.
func (m *Model) sortScope(i int, dir, spec string) tea.Cmd {
	key := config.DirSortKey(m.sortHost(i), dir)
	label := specLabel(spec)
	m.openMenu("Sort by "+label, []menuItem{
		{key: "t", label: "only this directory (" + dir + ")", run: func(m *Model) tea.Cmd {
			if m.cfg.DirSort == nil {
				m.cfg.DirSort = map[string]string{}
			}
			m.cfg.DirSort[key] = spec
			return m.saveSort("this directory: " + label)
		}},
		{key: "a", label: "all directories (directories with their own order keep it)", run: func(m *Model) tea.Cmd {
			m.cfg.Sort = spec
			delete(m.cfg.DirSort, key)
			msg := "all directories: " + label
			if n := len(m.cfg.DirSort); n > 0 {
				msg += fmt.Sprintf(", %d directories keep their own order (u then x resets one)", n)
			}
			return m.saveSort(msg)
		}},
	}, -1)
	return nil
}

// saveSort resorts both panes, writes the config and shows msg.
func (m *Model) saveSort(msg string) tea.Cmd {
	for _, p := range m.panes {
		p.rebuild(p.currentName())
	}
	if err := m.cfg.Save(); err != nil {
		m.setErr(fmt.Errorf("sorted, but the config could not be saved: %w", err))
		return nil
	}
	m.setStatus(msg)
	return nil
}
