package shell

import (
	"io"
	"strings"
	"testing"
)

// Ctrl+s is found in every form a terminal may send it, Ctrl+PgDn and
// Ctrl+t too. Other keys pass.
func TestKeysMatchEveryForm(t *testing.T) {
	k := DefaultKeys()
	for in, want := range map[string]Action{
		"ls\x13rest":           Back,
		"\x1b[115;5u":          Back, // kitty keyboard protocol
		"\x1b[27;5;115~":       Back, // modifyOtherKeys
		"\x1b[83;31;19;1;8;1_": Back, // win32-input-mode, left Ctrl
		"\x1b[17;29;0;1;8;1_\x1b[83;31;19;1;40;1_": Back, // Ctrl down first, NumLock on
		"\x1b[6;5~":           Next,
		"\x1b[5;5~":           Prev,
		"\x14":                New,
		"\x1b[34;81;0;1;8;1_": Next, // win32 Ctrl+PgDn
		"\x1b[1;5C":           Next, // Ctrl+→
		"\x1b[1;5D":           Prev, // Ctrl+←
		"\x1b[37;75;0;1;8;1_": Prev, // win32 Ctrl+←
	} {
		if i, _, a := k.match([]byte(in)); i < 0 || a != want {
			t.Errorf("%q: at %d action %v, want %v", in, i, a, want)
		}
	}
	for _, in := range []string{"ls -l\r", "\x1b[A", "\x1b[6~", "\x1b[D", "\x1b[1;3D", "\x1b[83;31;115;1;0;1_", "\x1b[83;31;19;0;8;1_"} {
		if i, _, a := k.match([]byte(in)); i >= 0 {
			t.Errorf("%q matched %v", in, a)
		}
	}
	if i, n, _ := k.match([]byte("ab\x1b[6;5~cd")); i != 2 || n != 6 {
		t.Errorf("position %d length %d", i, n)
	}
}

func TestParseKeys(t *testing.T) {
	k, err := ParseKeys(map[string]string{"back": "ctrl+q alt+left", "new": "alt+n"})
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]Action{"\x11": Back, "\x1b[1;3D": Back, "\x1bn": New, "\x1b[6;5~": Next} {
		if i, _, a := k.match([]byte(in)); i < 0 || a != want {
			t.Errorf("%q: %v", in, a)
		}
	}
	if i, _, _ := k.match([]byte("\x13")); i >= 0 {
		t.Error("Ctrl+s still goes back after the config gave back other keys")
	}
	for cfg, want := range map[string]string{
		"back=ctrl+c":    "the shell needs it",
		"back=s":         "use ctrl+",
		"back=ctrl+f12":  "unknown key",
		"go=ctrl+g":      `unknown action "go"`,
		"next=ctrl+pgup": "already given",
	} {
		name, v, _ := strings.Cut(cfg, "=")
		if _, err := ParseKeys(map[string]string{name: v}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", cfg, err, want)
		}
	}
	if got := KeyHelp(map[string]string{"next": "ctrl+pgdown alt+right"}, Next); got != "Ctrl+PgDn Alt+→" {
		t.Errorf("KeyHelp %q", got)
	}
}

// Ctrl+PgDn ends the attach with Next, the shell gets what came before.
func TestAttachReportsTheAction(t *testing.T) {
	f := newFake(t)
	inR, inW := io.Pipe()
	res := make(chan Action)
	go func() {
		a, _ := f.s.attach(inR, func() { inW.Close() }, &syncWriter{}, size, DefaultKeys(), "", "")
		res <- a
	}()
	inW.Write([]byte("pwd\x1b[6;5~"))
	if a := <-res; a != Next {
		t.Fatalf("action %v", a)
	}
	waitFor(t, "input before the key", func() bool { return f.input() == "pwd" })
}

// The screen shows as many of the last lines as fit under the bar, and
// nothing of a full-screen program that ended.
func TestScreenShowsTheLastLines(t *testing.T) {
	s := &Session{}
	s.hist = []byte("1\r\n2\r\n\x1b[?1049hVIM\x1b[?1049l3\r\n4\r\n5\r\n$ ")
	got := string(s.screen("BAR", 4))
	if want := "\x1b[H\x1b[2JBAR\r\n4\r\n5\r\n$ "; got != want {
		t.Errorf("screen %q, want %q", got, want)
	}
	s.alt = true
	if got := string(s.screen("BAR", 4)); got != "\x1b[?1049h" {
		t.Errorf("full-screen program: %q", got)
	}
	s.alt, s.repaints = false, true
	if got := string(s.screen("BAR", 4)); got != "\x1b[H\x1b[2J" {
		t.Errorf("pseudo console: %q", got)
	}
}
