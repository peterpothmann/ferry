package ui

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Key bindings of the file panes. The [keys] table of the config gives an
// action other keys, e.g. sort = "s" and sync = "w". The keys given replace
// all default keys of that action. Navigation (arrows, Enter, Backspace,
// Tab, Space, h j k l, 1–9) is fixed. Key names are those of bubbletea:
// "x", "X", "ctrl+k", "alt+x", "space".

type paneAction struct {
	name string
	keys []string // default keys, the first one is what paneKey handles
}

var paneActions = []paneAction{
	{"quit", []string{"q"}},
	{"copy", []string{"c"}},
	{"move", []string{"m"}},
	{"clip_copy", []string{"ctrl+c"}},
	{"clip_cut", []string{"ctrl+x"}},
	{"clip_paste", []string{"ctrl+v"}},
	{"open", []string{"o"}},
	{"open_app", []string{"p"}},
	{"mkdir", []string{"n"}},
	{"new_file", []string{"f"}},
	{"delete", []string{"d", "delete"}},
	{"undo_delete", []string{"ctrl+z"}},
	{"trash", []string{"ctrl+d"}},
	{"jobs", []string{"ctrl+b"}},
	{"sizes", []string{"ctrl+u"}},
	{"rename", []string{"r"}},
	{"sort", []string{"u"}},
	{"transfers", []string{"ctrl+p"}},
	{"find", []string{"ctrl+f"}},
	{"jump", []string{"/"}},
	{"goto", []string{"g"}},
	{"home", []string{"~"}},
	{"hidden", []string{"."}},
	{"reload", []string{"ctrl+r"}},
	{"mark_all", []string{"a"}},
	{"select_all", []string{"ctrl+a"}},
	{"select_pattern", []string{"+"}},
	{"copy_path", []string{"y"}},
	{"bookmarks", []string{"b"}},
	{"quick_jump", []string{"'"}},
	{"mirror", []string{"="}},
	{"run", []string{":"}},
	{"shell", []string{"ctrl+t"}},
	{"last_shell", []string{"ctrl+s"}},
	{"shells", []string{"t"}},
	{"sync", []string{"s"}},
	{"links", []string{"ctrl+l"}},
	{"help", []string{"?"}},
	{"settings", []string{","}},
}

// fixedKeys cannot be given to an action, they move around.
var fixedKeys = []string{"up", "down", "left", "right", "enter", "backspace", "tab", "shift+tab", " ",
	"shift+up", "shift+down", "pgup", "pgdown", "home", "end", "esc", "insert",
	"h", "j", "k", "l", "1", "2", "3", "4", "5", "6", "7", "8", "9"}

// keymap translates pressed keys into default keys. "" = the key does
// nothing because its action has other keys now.
type keymap struct {
	to   map[string]string
	user map[string][]string // first default key of a changed action → keys from the config
	off  map[string]bool     // all default keys of changed actions
}

// newKeymap reads the [keys] table. Errors name every bad entry, the good
// entries still apply.
func newKeymap(cfg map[string]string) (keymap, error) {
	km := keymap{to: map[string]string{}, user: map[string][]string{}, off: map[string]bool{}}
	byName := map[string]paneAction{}
	for _, a := range paneActions {
		byName[a.name] = a
	}
	var problems []string
	owner := map[string]string{} // key → action that got it in the config
	names := make([]string, 0, len(cfg))
	for n := range cfg {
		names = append(names, n)
	}
	sort.Strings(names)
	type grant struct {
		a    paneAction
		keys []string
	}
	var grants []grant
	for _, n := range names {
		a, ok := byName[n]
		if !ok {
			problems = append(problems, fmt.Sprintf("unknown action %q", n))
			continue
		}
		var keys []string
		for _, k := range strings.Fields(cfg[n]) {
			if k == "space" {
				k = " "
			}
			switch {
			case slices.Contains(fixedKeys, k):
				problems = append(problems, fmt.Sprintf("%s: %q is a fixed key", n, k))
			case owner[k] != "":
				problems = append(problems, fmt.Sprintf("%s: %q is already given to %s", n, k, owner[k]))
			default:
				owner[k] = n
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			if strings.TrimSpace(cfg[n]) == "" {
				problems = append(problems, fmt.Sprintf("%s: no key given", n))
			}
			continue
		}
		if slices.Equal(keys, a.keys) { // the default keys, nothing to change
			continue
		}
		grants = append(grants, grant{a, keys})
	}
	// first the old keys of the changed actions stop working, then the new
	// keys get their action, so swapping two keys works
	for _, g := range grants {
		for _, k := range g.a.keys {
			km.to[k] = ""
			km.off[k] = true
		}
		km.user[g.a.keys[0]] = g.keys
	}
	for _, g := range grants {
		for _, k := range g.keys {
			km.to[k] = g.a.keys[0]
		}
	}
	// a key taken from an action that is not in the table leaves that action
	// without a key (actions in the table got "already given" above)
	for _, g := range grants {
		for _, k := range g.keys {
			for _, a := range paneActions {
				_, listed := cfg[a.name]
				if a.name != g.a.name && slices.Contains(a.keys, k) && km.user[a.keys[0]] == nil && !listed {
					problems = append(problems, fmt.Sprintf("%s: %q is the key of %s, give %s another key too",
						g.a.name, k, a.name, a.name))
				}
			}
		}
	}
	if len(problems) > 0 {
		return km, fmt.Errorf("config [keys]: %s", strings.Join(problems, "; "))
	}
	return km, nil
}

// translate returns the default key for a pressed key, and false if the key
// is switched off.
func (km keymap) translate(s string) (string, bool) {
	t, ok := km.to[s]
	if !ok {
		return s, true
	}
	return t, t != ""
}

// label shows the key of the action whose first default key is def, for
// hints and help: the configured key if there is one.
func (km keymap) label(def string) string {
	if u, ok := km.user[def]; ok {
		return keyName(u[0])
	}
	return def
}

// fillKeys adds every action that keys does not list yet with its default
// keys, so the config file shows all of them. It reports whether it added
// one.
func fillKeys(keys *map[string]string) bool {
	if *keys == nil {
		*keys = map[string]string{}
	}
	added := migrateKeys(*keys)
	for _, a := range paneActions {
		if _, ok := (*keys)[a.name]; !ok {
			(*keys)[a.name] = strings.Join(a.keys, " ")
			added = true
		}
	}
	return added
}

// oldKeys are the default keys before the keys were reworked (2026-12-01).
// A config file of an older ferry lists every action with its keys, so an
// action that still has its old default there gets the new default. Keys
// the user chose stay. Actions that are gone are dropped.
var oldKeys = map[string]string{
	"trash": "Z", "jobs": "J", "sizes": "D", "transfers": "T", "find": "F",
	"run": ": !", "shell": "S", "links": "L",
	"copy_dir_path": "", "copy_entry_path": "", "save_bookmark": "",
}

// migrateKeys removes the old defaults and the gone actions from keys, so
// fillKeys puts the new defaults in. It reports whether it changed keys.
func migrateKeys(keys map[string]string) bool {
	changed := false
	for name, old := range oldKeys {
		if v, ok := keys[name]; ok && (old == "" || v == old) {
			delete(keys, name)
			changed = true
		}
	}
	return changed
}

func keyName(k string) string {
	switch k {
	case " ":
		return "Space"
	case "delete":
		return "Del"
	}
	if strings.HasPrefix(k, "ctrl+") || strings.HasPrefix(k, "alt+") {
		i := strings.Index(k, "+")
		rest := k[i+1:]
		if len(rest) > 1 { // a letter stays small: Ctrl+S would read as Ctrl+Shift+S
			rest = strings.ToUpper(rest[:1]) + rest[1:]
		}
		return strings.ToUpper(k[:1]) + k[1:i+1] + rest
	}
	return k
}

// helpKeys rewrites the key column of a help row: default keys of changed
// actions become the configured keys.
func (km keymap) helpKeys(col string) string {
	if len(km.user) == 0 {
		return col
	}
	var out []string
	changed := false
	for _, tok := range strings.Fields(col) {
		k := tok // single characters keep their case: y and Y differ
		if len(tok) > 1 {
			k = strings.ToLower(tok)
			if k == "del" {
				k = "delete"
			}
		}
		switch u, ok := km.user[k]; {
		case ok: // first default key of a changed action
			for _, x := range u {
				out = append(out, keyName(x))
			}
			changed = true
		case km.off[k]: // another default key of a changed action
			changed = true
		default:
			out = append(out, tok)
		}
	}
	if !changed {
		return col
	}
	return strings.Join(out, " ")
}

// normalKey handles a key in the file panes: configured keys first become
// the default key of their action.
func (m *Model) normalKey(k tea.KeyMsg) tea.Cmd {
	s, ok := m.keys.translate(k.String())
	if !ok {
		return nil
	}
	return m.paneKey(s)
}
