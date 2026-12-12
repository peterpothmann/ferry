package ui

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/fsys"
)

func TestServerTrashAndUndo(t *testing.T) {
	m, _ := setup(t)
	f := m.panes[1].fs
	press(t, m, "tab")
	for m.panes[1].currentName() != "run.sh" {
		press(t, m, "j")
	}
	press(t, m, "d")
	if m.mode != modeMenu || !strings.Contains(m.menu.items[0].label, "server trash") {
		t.Fatalf("delete menu: mode %v", m.mode)
	}
	press(t, m, "enter") // the first choice: the trash
	if _, err := f.Lstat(demo.Home + "/project/run.sh"); err == nil {
		t.Fatal("run.sh still there")
	}
	home, _ := f.Home() // "/" on the demo server
	es, err := f.ReadDir(f.Join(home, trashName))
	if err != nil || len(es) != 1 {
		t.Fatalf("trash: %v %v (status %q)", es, err, m.status)
	}
	batch := f.Join(home, trashName, es[0].Name)
	if _, err := f.Lstat(batch + "/run.sh"); err != nil {
		t.Fatalf("not in the trash: %v (status %q)", err, m.status)
	}
	r, err := f.Open(batch + "/" + trashInfo)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 200)
	n, _ := r.Read(b)
	r.Close()
	if !strings.Contains(string(b[:n]), "run.sh\t"+demo.Home+"/project/run.sh") {
		t.Errorf("info file: %q", b[:n])
	}
	if !strings.Contains(m.status, "Ctrl+z") {
		t.Errorf("status %q", m.status)
	}

	press(t, m, "ctrl+z")
	if _, err := f.Lstat(demo.Home + "/project/run.sh"); err != nil {
		t.Fatalf("Ctrl+z did not bring it back: %v (status %q)", err, m.status)
	}
	if _, err := f.Lstat(batch); err == nil {
		t.Error("the empty trash directory stays")
	}
	press(t, m, "ctrl+z")
	if !strings.Contains(m.status, "nothing to bring back") {
		t.Errorf("second Ctrl+z: %q", m.status)
	}
}

func TestTrashDirFromTheConfigComesFirst(t *testing.T) {
	m, _ := setupWith(t, func(cfg *config.Config, o *Options) {
		cfg.TrashDirs = map[string]string{"demo": demo.Home + "/mytrash"}
	})
	f := m.panes[1].fs
	press(t, m, "tab")
	for m.panes[1].currentName() != "README.md" {
		press(t, m, "j")
	}
	press(t, m, "d", "y")
	es, err := f.ReadDir(demo.Home + "/mytrash")
	if err != nil || len(es) != 1 {
		t.Fatalf("mytrash: %v %v (status %q)", es, err, m.status)
	}
	home, _ := f.Home()
	if _, err := f.Lstat(f.Join(home, trashName)); err == nil {
		t.Error("~/.ferry-trash was used although trash_dirs is set")
	}
	if got := m.trashRoots(); len(got) != 1 || got[0] != demo.Home+"/mytrash" {
		t.Errorf("remembered roots %v", got)
	}
}

func TestPermanentDeleteAndLocalRecycle(t *testing.T) {
	m, local := setup(t)
	os.WriteFile(filepath.Join(local, "a.txt"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(local, "b.txt"), []byte("b"), 0o644)
	press(t, m, "ctrl+r", "j") // a.txt
	press(t, m, "d", "y")
	if _, err := os.Stat(filepath.Join(local, "a.txt")); err == nil || !strings.Contains(m.status, "recycle bin") {
		t.Fatalf("recycle: %v, status %q", err, m.status)
	}
	press(t, m, "ctrl+z")
	if !strings.Contains(m.status, "restore them there") {
		t.Errorf("Ctrl+z after recycling: %q", m.status)
	}
	press(t, m, "d", "p") // b.txt, permanently
	if _, err := os.Stat(filepath.Join(local, "b.txt")); err == nil || !strings.Contains(m.status, "permanently") {
		t.Fatalf("permanent: %v, status %q", err, m.status)
	}

	// a drive without a recycle bin offers only permanent deletion
	m.canRecycle = func(string) bool { return false }
	os.WriteFile(filepath.Join(local, "c.txt"), []byte("c"), 0o644)
	press(t, m, "ctrl+r", "j", "d")
	if len(m.menu.items) != 2 || m.menu.items[0].key != "p" || !strings.Contains(m.menu.title, "no recycle bin") {
		t.Fatalf("menu without recycle bin: %q %v", m.menu.title, m.menu.items)
	}
}

func TestOldTrashIsEmptied(t *testing.T) {
	m, _ := setup(t)
	f := m.panes[1].fs
	home, _ := f.Home()
	root := f.Join(home, trashName)
	old := root + "/" + time.Now().AddDate(0, 0, -10).Format(trashStamp)
	fresh := root + "/" + time.Now().AddDate(0, 0, -1).Format(trashStamp)
	for _, d := range []string{old + "/x", fresh} {
		if err := f.MkdirAll(d); err != nil {
			t.Fatal(err)
		}
	}
	drive(t, m, m.emptyOldTrash())
	if _, err := f.Lstat(old); err == nil {
		t.Error("the 10 days old delete is still there")
	}
	if _, err := f.Lstat(fresh); err != nil {
		t.Error("the 1 day old delete was removed")
	}
	if !strings.Contains(m.status, "older than 7 days") {
		t.Errorf("status %q", m.status)
	}
}

// Moving into and out of the trash never replaces what is at the target.
func TestRenameNoReplaceKeepsTheTarget(t *testing.T) {
	m, local := setup(t)
	for _, f := range []fsys.FS{m.panes[1].fs, m.panes[0].fs} {
		dir := demo.Home
		if !f.IsRemote() {
			dir = local
		}
		a, b := f.Join(dir, "rn-a.txt"), f.Join(dir, "rn-b.txt")
		for p, text := range map[string]string{a: "a", b: "b"} {
			w, err := f.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(text))
			w.Close()
		}
		err := fsys.RenameNoReplace(f, a, b)
		if !errors.Is(err, fs.ErrExist) {
			t.Fatalf("%s: err %v, want ErrExist", f.Label(), err)
		}
		r, _ := f.Open(b)
		got, _ := io.ReadAll(r)
		r.Close()
		if string(got) != "b" {
			t.Fatalf("%s: the target was replaced: %q", f.Label(), got)
		}
		if err := fsys.RenameNoReplace(f, a, f.Join(dir, "rn-c.txt")); err != nil {
			t.Fatalf("%s: rename to a free name: %v", f.Label(), err)
		}
	}
}

func TestTrashCandidates(t *testing.T) {
	m, _ := setup(t)
	got := trashCandidates(m.panes[1].fs, "/work/me/.ferry-trash", "/home/me", "/work/me/bees/out/run1")
	want := []string{"/work/me/.ferry-trash", "/home/me/.ferry-trash", "/work/.ferry-trash",
		"/work/me/bees/.ferry-trash", "/work/me/bees/out/.ferry-trash"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}
