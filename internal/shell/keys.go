package shell

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Action is what a key inside an attached shell asks ferry to do. The shell
// never sees these keys.
type Action int

const (
	Exited Action = iota // the shell ended
	Back                 // back to ferry, the shell keeps running
	Next                 // the next shell
	Prev                 // the previous shell
	New                  // a new shell
	Keep                 // keep the shell after ferry ends, or not any more
)

// ActionNames are the names of the actions in the config.
var ActionNames = map[Action]string{Back: "back", Next: "next", Prev: "prev", New: "new", Keep: "keep"}

// DefaultKeyNames are the keys of the actions when the config gives none.
var DefaultKeyNames = map[string]string{"back": "ctrl+s", "next": "ctrl+right ctrl+pgdown", "prev": "ctrl+left ctrl+pgup",
	"new": "ctrl+t", "keep": "ctrl+k"}

// A key arrives in one of several forms, depending on what the terminal
// was asked for: Ctrl+s is 0x13, but a program that switched on the kitty
// keyboard protocol or modifyOtherKeys gets ESC[115;5u or ESC[27;5;115~, and
// in the win32-input-mode of Windows Terminal (which a local ConPTY asks
// for) every key is ESC[Vk;Sc;Uc;Kd;Cs;Rc_. A key matches in any form.
type keyDef struct {
	seqs [][]byte
	vk   int // win32-input-mode: virtual key code, 0 = none
	ctrl bool
	alt  bool
}

// Keys holds the keys of each action.
type Keys map[Action][]keyDef

// ParseKeys reads names like "ctrl+s" or "ctrl+pgdown alt+right" per
// action name (see ActionNames). Missing actions get their default keys.
func ParseKeys(names map[string]string) (Keys, error) {
	k := Keys{}
	var problems []string
	used := map[string]string{}
	for a, an := range ActionNames {
		v, ok := names[an]
		if !ok {
			v = DefaultKeyNames[an]
		}
		for _, n := range strings.Fields(v) {
			d, err := parseKey(n)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", an, err))
				continue
			}
			if other := used[n]; other != "" {
				problems = append(problems, fmt.Sprintf("%s: %q is already given to %s", an, n, other))
				continue
			}
			used[n] = an
			k[a] = append(k[a], d)
		}
	}
	for n := range names {
		if !knownAction(n) {
			problems = append(problems, fmt.Sprintf("unknown action %q", n))
		}
	}
	if len(problems) > 0 {
		return k, fmt.Errorf("config [shell_keys]: %s", strings.Join(problems, "; "))
	}
	return k, nil
}

func knownAction(n string) bool {
	for _, an := range ActionNames {
		if an == n {
			return true
		}
	}
	return false
}

// DefaultKeys are the keys without a config.
func DefaultKeys() Keys {
	k, _ := ParseKeys(nil)
	return k
}

var arrows = map[string]struct {
	final byte
	vk    int
}{"up": {'A', 0x26}, "down": {'B', 0x28}, "right": {'C', 0x27}, "left": {'D', 0x25}}

func parseKey(name string) (keyDef, error) {
	mod, key, ok := strings.Cut(strings.ToLower(name), "+")
	if !ok || (mod != "ctrl" && mod != "alt") {
		return keyDef{}, fmt.Errorf("%q: use ctrl+… or alt+…", name)
	}
	ctrl := mod == "ctrl"
	param := "3" // the modifier parameter of xterm: 3 = Alt, 5 = Ctrl
	if ctrl {
		param = "5"
	}
	switch {
	case len(key) == 1 && key[0] >= 'a' && key[0] <= 'z':
		c := key[0]
		if !ctrl {
			return keyDef{seqs: [][]byte{{0x1b, c}}, vk: int(c - 'a' + 'A'), alt: true}, nil
		}
		if strings.IndexByte("chijm", c) >= 0 { // interrupt, backspace, tab, newline, enter
			return keyDef{}, fmt.Errorf("%q: the shell needs it", name)
		}
		code := strconv.Itoa(int(c))
		return keyDef{seqs: [][]byte{{c - 'a' + 1}, []byte("\x1b[" + code + ";5u"), []byte("\x1b[27;5;" + code + "~")},
			vk: int(c - 'a' + 'A'), ctrl: true}, nil
	case key == "pgup" || key == "pgdown":
		n, vk := "5", 0x21
		if key == "pgdown" {
			n, vk = "6", 0x22
		}
		return keyDef{seqs: [][]byte{[]byte("\x1b[" + n + ";" + param + "~")}, vk: vk, ctrl: ctrl, alt: !ctrl}, nil
	}
	if a, ok := arrows[key]; ok {
		return keyDef{seqs: [][]byte{[]byte("\x1b[1;" + param + string(a.final))}, vk: a.vk, ctrl: ctrl, alt: !ctrl}, nil
	}
	return keyDef{}, fmt.Errorf("%q: unknown key (a–z, pgup, pgdown, left, right, up, down)", name)
}

// match finds the first key of k in b. It returns where the key starts, how
// long it is and its action, or i = -1.
func (k Keys) match(b []byte) (i, n int, a Action) {
	i = -1
	for act, defs := range k {
		for _, d := range defs {
			for _, s := range d.seqs {
				if j := bytes.Index(b, s); j >= 0 && (i < 0 || j < i) {
					i, n, a = j, len(s), act
				}
			}
		}
	}
	for off := 0; off < len(b); {
		j := bytes.Index(b[off:], []byte("\x1b["))
		if j < 0 || i >= 0 && off+j >= i {
			break
		}
		start := off + j
		ln, f, ok := win32Key(b[start:])
		if !ok {
			off = start + 2
			continue
		}
		if f[3] == 1 { // key down
			ctrl, alt := f[4]&0x0c != 0, f[4]&0x03 != 0
			for act, defs := range k {
				for _, d := range defs {
					if d.vk != 0 && d.vk == f[0] && d.ctrl == ctrl && d.alt == alt {
						return start, ln, act
					}
				}
			}
		}
		off = start + ln
	}
	return i, n, a
}

// win32Key parses ESC[Vk;Sc;Uc;Kd;Cs;Rc_ at the start of b.
func win32Key(b []byte) (n int, f [6]int, ok bool) {
	i, field := 2, 0
	for ; i < len(b) && field < 6; i++ {
		c := b[i]
		switch {
		case c >= '0' && c <= '9':
			f[field] = f[field]*10 + int(c-'0')
		case c == ';':
			field++
		case c == '_':
			return i + 1, f, field >= 3
		default:
			return 0, f, false
		}
	}
	return 0, f, false
}

// FirstKeyHelp describes the first key of an action, for short hints.
func FirstKeyHelp(names map[string]string, a Action) string {
	first, _, _ := strings.Cut(KeyHelp(names, a), " ")
	return first
}

// KeyHelp describes the keys of an action for hints: "Ctrl+s".
func KeyHelp(names map[string]string, a Action) string {
	an := ActionNames[a]
	v, ok := names[an]
	if !ok {
		v = DefaultKeyNames[an]
	}
	var out []string
	for _, n := range strings.Fields(v) {
		out = append(out, prettyKey(n))
	}
	return strings.Join(out, " ")
}

func prettyKey(n string) string {
	parts := strings.Split(n, "+")
	for i, p := range parts {
		switch p {
		case "pgup":
			parts[i] = "PgUp"
		case "pgdown":
			parts[i] = "PgDn"
		case "left", "right", "up", "down":
			parts[i] = map[string]string{"left": "←", "right": "→", "up": "↑", "down": "↓"}[p]
		default:
			if len(p) > 1 { // a letter stays small: Ctrl+S would read as Ctrl+Shift+S
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
	}
	return strings.Join(parts, "+")
}
