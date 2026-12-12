package autosync

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/fsys"
	"ferry/internal/syncer"
)

func info(size int64) *syncer.Info { return &syncer.Info{Size: size, MTime: 1} }

func TestPlanDirections(t *testing.T) {
	items := []syncer.Item{
		{Key: "a", Rel: "a", L: info(1), R: info(2), Status: syncer.ChangedRight},
		{Key: "b", Rel: "b", L: info(1), Status: syncer.NewLeft},
		{Key: "c", Rel: "c", R: info(1), Status: syncer.NewRight},
		{Key: "d", Rel: "d", R: info(9), Status: syncer.DeletedLeft, Base: &syncer.BaseEntry{L: *info(9), R: *info(9)}},
		{Key: "e", Rel: "e", L: info(1), R: info(3), Status: syncer.Conflict, Reason: "changed on both sides"},
		{Key: "f", Rel: "f", L: info(1), R: info(1), Status: syncer.Equal},
	}
	actions := func(dec Decision) string {
		var parts []string
		for _, it := range dec.Todo {
			parts = append(parts, fmt.Sprintf("%s%d", it.Rel, it.Action))
		}
		for _, it := range dec.Forget {
			parts = append(parts, it.Rel+"forget")
		}
		for _, is := range dec.Issues {
			parts = append(parts, is.Rel+"!")
		}
		return strings.Join(parts, " ")
	}
	cases := []struct {
		d    Direction
		del  bool
		want string
	}{
		// up mirrors local: the server-side change of a is undone, c (server
		// only, never synced) stays, d (deleted locally) is forgotten
		{Up, false, fmt.Sprintf("a%d b%d e%d dforget", syncer.ToRight, syncer.ToRight, syncer.ToRight)},
		{Up, true, fmt.Sprintf("a%d b%d e%d c%d d%d", syncer.ToRight, syncer.ToRight, syncer.ToRight, syncer.DeleteRight, syncer.DeleteRight)},
		{Down, false, fmt.Sprintf("a%d c%d d%d e%d", syncer.ToLeft, syncer.ToLeft, syncer.ToLeft, syncer.ToLeft)},
		{Down, true, fmt.Sprintf("a%d c%d d%d e%d b%d", syncer.ToLeft, syncer.ToLeft, syncer.ToLeft, syncer.ToLeft, syncer.DeleteLeft)},
		// both: conflicts and (without delete) deletions are left to the user
		{Both, false, fmt.Sprintf("a%d b%d c%d d! e!", syncer.ToLeft, syncer.ToRight, syncer.ToLeft)},
		{Both, true, fmt.Sprintf("a%d b%d c%d d%d e!", syncer.ToLeft, syncer.ToRight, syncer.ToLeft, syncer.DeleteRight)},
	}
	for _, c := range cases {
		if got := actions(Plan(items, c.d, c.del)); got != c.want {
			t.Errorf("%s delete=%v:\n got %s\nwant %s", c.d, c.del, got, c.want)
		}
	}
}

func TestPlanHoldsMassDeletion(t *testing.T) {
	var items []syncer.Item
	for i := 0; i < 12; i++ {
		items = append(items, syncer.Item{Key: fmt.Sprint(i), Rel: fmt.Sprint(i), L: info(1), Status: syncer.DeletedRight})
	}
	items = append(items, syncer.Item{Key: "x", Rel: "x", L: info(1), R: info(1), Status: syncer.Equal})
	dec := Plan(items, Both, true)
	if len(dec.Todo) != 0 || len(dec.Issues) != 1 || !strings.Contains(dec.Issues[0].Text, "12 of 13") {
		t.Fatalf("todo %d, issues %+v", len(dec.Todo), dec.Issues)
	}
}

// ---- engine ------------------------------------------------------------------

type env struct {
	t      *testing.T
	local  string
	remote *fsys.Remote
	root   string // remote root
	opts   Options

	mu     sync.Mutex
	events []Event
}

func newEnv(t *testing.T) *env {
	t.Helper()
	c, err := demo.Client(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	e := &env{t: t, local: t.TempDir(), remote: fsys.NewRemote(c, "demo"), root: demo.Home + "/project"}
	e.opts = Options{
		Host: "demo", Local: fsys.NewLocal(), Remote: e.remote,
		StateDir: t.TempDir(), BackupRoot: t.TempDir(), Ignore: []string{".git"},
		LocalInterval: 20 * time.Millisecond, RemoteInterval: 150 * time.Millisecond, Settle: 40 * time.Millisecond,
		OnEvent: func(ev Event) {
			e.mu.Lock()
			e.events = append(e.events, ev)
			e.mu.Unlock()
		},
	}
	return e
}

func (e *env) engine(links ...config.Link) *Engine {
	en := New(e.opts)
	en.Set(links)
	e.t.Cleanup(en.Close)
	return en
}

func (e *env) link(d Direction, del bool) config.Link {
	return config.Link{Name: "p", Host: "demo", Local: e.local, Remote: e.root, Direction: string(d), Delete: del}
}

func (e *env) writeLocal(rel, content string) {
	e.t.Helper()
	p := filepath.Join(e.local, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) readLocal(rel string) string {
	b, err := os.ReadFile(filepath.Join(e.local, filepath.FromSlash(rel)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func (e *env) writeRemote(rel, content string) {
	e.t.Helper()
	w, err := e.remote.Create(e.root + "/" + rel)
	if err != nil {
		e.t.Fatal(err)
	}
	io.WriteString(w, content)
	w.Close()
}

func (e *env) readRemote(rel string) string {
	r, err := e.remote.Open(e.root + "/" + rel)
	if err != nil {
		return "<missing>"
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func (e *env) eventually(what string, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			e.mu.Lock()
			var log []string
			for _, ev := range e.events {
				log = append(log, ev.Text)
			}
			e.mu.Unlock()
			e.t.Fatalf("timeout waiting for %s\nevents:\n  %s", what, strings.Join(log, "\n  "))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *env) state(en *Engine) State {
	return en.States()[0]
}

// settled waits until a cycle found nothing left to do.
func (e *env) settled(en *Engine) {
	e.t.Helper()
	e.eventually("settled", func() bool {
		s := e.state(en)
		return s.Phase == Idle && s.Waiting == 0 && !s.LastSync.IsZero() && e.readLocal("slurm-4711.out") != "<missing>"
	})
}

func TestUpMirrorsLocal(t *testing.T) {
	e := newEnv(t)
	e.writeLocal("run.sh", "#!/bin/bash\necho local version\n")
	e.writeLocal("new/notes.txt", "notes")
	en := e.engine(e.link(Up, false))

	e.eventually("upload", func() bool {
		return e.readRemote("new/notes.txt") == "notes" && e.readRemote("run.sh") == "#!/bin/bash\necho local version\n"
	})
	// files only on the server stay, deletions are off
	if e.readRemote("model.py") == "<missing>" {
		t.Error("server-only file deleted")
	}
	// the overwritten server version is in the backup
	matches, _ := filepath.Glob(filepath.Join(e.opts.BackupRoot, "auto", "p", "*", "server", "run.sh"))
	if len(matches) != 1 {
		t.Errorf("backup of run.sh: %v", matches)
	}

	// a change on the server is undone: the server mirrors local
	e.writeRemote("run.sh", "edited on the server, longer than before\n")
	en.SyncNow("p")
	e.eventually("restore", func() bool { return e.readRemote("run.sh") == "#!/bin/bash\necho local version\n" })

	// a local change goes up
	e.writeLocal("new/notes.txt", "notes, second version")
	e.eventually("second upload", func() bool { return e.readRemote("new/notes.txt") == "notes, second version" })
	if s := e.state(en); s.Phase != Idle && s.Phase != Syncing {
		t.Errorf("phase %v err %q", s.Phase, s.Err)
	}
	// no leftover temporary files
	es, _ := e.remote.ReadDir(e.root + "/new")
	for _, x := range es {
		if strings.HasSuffix(x.Name, ".part") {
			t.Errorf("leftover %s", x.Name)
		}
	}
}

func TestDownWithDeletions(t *testing.T) {
	e := newEnv(t)
	en := e.engine(e.link(Down, true))
	e.settled(en)
	if e.opts.Local.IsWindows() && e.readLocal("data/plot_v2_.txt") == "<missing>" {
		t.Fatal("server name not adapted for Windows")
	}

	if err := e.remote.Remove(e.root + "/run.sh"); err != nil {
		t.Fatal(err)
	}
	e.writeRemote("model.py", "changed on the server, longer than the original version of the file\n")
	en.SyncNow("p")
	e.eventually("delete and update", func() bool {
		return e.readLocal("run.sh") == "<missing>" && strings.HasPrefix(e.readLocal("model.py"), "changed on the server")
	})
	// a local edit is undone, the local side mirrors the server
	e.writeLocal("README.md", "local scribble")
	e.eventually("restore", func() bool { return strings.HasPrefix(e.readLocal("README.md"), "# Demo project") })
}

func TestBothReportsConflicts(t *testing.T) {
	e := newEnv(t)
	en := e.engine(e.link(Both, false))
	e.settled(en)

	e.writeLocal("run.sh", "local edit, quite a bit longer\n")
	e.eventually("upload", func() bool { return e.readRemote("run.sh") == "local edit, quite a bit longer\n" })
	e.writeRemote("model.py", "server edit, which is longer than before, much longer\n")
	en.SyncNow("p")
	e.eventually("download", func() bool { return strings.HasPrefix(e.readLocal("model.py"), "server edit") })

	// both sides change the same file: nothing is overwritten, an issue is reported
	e.writeLocal("README.md", "local version of the readme\n")
	e.writeRemote("README.md", "server version\n")
	en.SyncNow("p")
	e.eventually("conflict", func() bool {
		s := e.state(en)
		return len(s.Issues) == 1 && s.Issues[0].Rel == "README.md" && strings.Contains(s.Issues[0].Text, "conflict")
	})
	time.Sleep(200 * time.Millisecond) // a few more cycles
	if e.readLocal("README.md") != "local version of the readme\n" || e.readRemote("README.md") != "server version\n" {
		t.Errorf("conflict resolved without the user: local %q server %q", e.readLocal("README.md"), e.readRemote("README.md"))
	}
	// local deletion with deletions off: reported, server copy stays
	os.Remove(filepath.Join(e.local, "run.sh"))
	e.eventually("deletion issue", func() bool {
		for _, is := range e.state(en).Issues {
			if is.Rel == "run.sh" {
				return true
			}
		}
		return false
	})
	if e.readRemote("run.sh") == "<missing>" {
		t.Error("deleted on the server although deletions are off")
	}
}

func TestSecondProcessWaits(t *testing.T) {
	e := newEnv(t)
	first := e.engine(e.link(Both, false))
	e.eventually("first runs", func() bool { return e.state(first).Phase == Idle })
	second := e.engine(e.link(Both, false))
	e.eventually("second waits", func() bool { return e.state(second).Phase == Locked })
	first.Close()
	e.eventually("second takes over", func() bool { return e.state(second).Phase == Idle })
}

func TestHoldStopsCycles(t *testing.T) {
	e := newEnv(t)
	en := e.engine(e.link(Up, false))
	e.eventually("idle", func() bool { return e.state(en).Phase == Idle })
	release, wait := en.Hold(e.local, e.root)
	wait()
	e.writeLocal("held.txt", "x")
	time.Sleep(300 * time.Millisecond)
	if e.readRemote("held.txt") != "<missing>" {
		t.Fatal("uploaded while held")
	}
	if s := e.state(en); s.Phase != Held {
		t.Errorf("phase %v", s.Phase)
	}
	release()
	e.eventually("upload after release", func() bool { return e.readRemote("held.txt") == "x" })
}

func TestPreviewWritesNothing(t *testing.T) {
	e := newEnv(t)
	e.writeLocal("run.sh", "different")
	en := New(e.opts)
	s, err := en.Preview(context.Background(), e.link(Up, true))
	if err != nil {
		t.Fatal(err)
	}
	if s.OverwriteServer != 1 || s.DeleteServer == 0 || s.Upload != 0 {
		t.Errorf("summary %+v", s)
	}
	if e.readRemote("run.sh") == "different" {
		t.Error("preview wrote")
	}
	if des, _ := os.ReadDir(e.opts.StateDir); len(des) != 0 {
		t.Errorf("preview saved state: %v", des)
	}
}

func TestInvalidLink(t *testing.T) {
	e := newEnv(t)
	en := e.engine(config.Link{Name: "bad", Local: "relative", Remote: e.root, Direction: "up"},
		config.Link{Name: "dir", Local: e.local, Remote: e.root, Direction: "sideways"})
	for _, s := range en.States() {
		if s.Phase != Failed || s.Err == "" {
			t.Errorf("%s: phase %v err %q", s.Link.Name, s.Phase, s.Err)
		}
	}
}

// After the settle time a change is applied without a second full
// comparison: one scan sees it, the next step only checks that the file is
// still as the scan saw it.
func TestSettleDoesNotCompareAgain(t *testing.T) {
	e := newEnv(t)
	e.opts.RemoteInterval = time.Hour // only local changes start a cycle
	en := e.engine(e.link(Up, false))
	e.eventually("first cycle", func() bool { return !e.state(en).LastSync.IsZero() })
	before := en.compares.Load()

	// written outside and moved in, so the link never sees a half written file
	tmp := filepath.Join(t.TempDir(), "fresh.txt")
	if err := os.WriteFile(tmp, []byte("new file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(e.local, "fresh.txt")); err != nil {
		t.Fatal(err)
	}
	e.eventually("upload", func() bool { return e.readRemote("fresh.txt") == "new file" })
	e.eventually("idle", func() bool { s := e.state(en); return s.Phase == Idle && s.Waiting == 0 })
	if n := en.compares.Load() - before; n != 1 {
		t.Errorf("%d full comparisons for one new file, want 1", n)
	}
}

// A file that changes while the link waits for it to settle is not uploaded
// half done: the quick step sees the change and a full comparison starts over.
func TestSettleNoticesChangeAfterComparison(t *testing.T) {
	e := newEnv(t)
	e.opts.RemoteInterval = time.Hour
	e.opts.Settle = 400 * time.Millisecond
	en := e.engine(e.link(Up, false))
	e.eventually("first cycle", func() bool { return !e.state(en).LastSync.IsZero() })

	e.writeLocal("log.txt", "first")
	time.Sleep(200 * time.Millisecond) // after the comparison, before the settle time ends
	e.writeLocal("log.txt", "second version, longer")
	e.eventually("final version", func() bool { return e.readRemote("log.txt") == "second version, longer" })
	if got := e.readRemote("log.txt"); got == "first" {
		t.Error("the first version was uploaded")
	}
	_ = en
}

func TestPlanFindsRenames(t *testing.T) {
	at := func(size, mtime int64) *syncer.Info { return &syncer.Info{Size: size, MTime: mtime} }
	items := []syncer.Item{
		// a.txt → b.txt: unique size and time
		{Key: "a.txt", Rel: "a.txt", RRel: "a.txt", R: at(10, 999), Status: syncer.DeletedLeft}, // server time differs
		{Key: "b.txt", Rel: "b.txt", LRel: "b.txt", L: at(10, 100), Status: syncer.NewLeft},
		// a renamed directory: two files with the same size and time, the
		// names decide
		{Key: "old/x.csv", Rel: "old/x.csv", RRel: "old/x.csv", R: at(5, 200), Status: syncer.DeletedLeft},
		{Key: "old/y.csv", Rel: "old/y.csv", RRel: "old/y.csv", R: at(5, 200), Status: syncer.DeletedLeft},
		{Key: "new/x.csv", Rel: "new/x.csv", LRel: "new/x.csv", L: at(5, 200), Status: syncer.NewLeft},
		{Key: "new/y.csv", Rel: "new/y.csv", LRel: "new/y.csv", L: at(5, 200), Status: syncer.NewLeft},
		// ambiguous: two gone, one new with another name, no rename
		{Key: "p.dat", Rel: "p.dat", RRel: "p.dat", R: at(7, 300), Status: syncer.DeletedLeft},
		{Key: "q.dat", Rel: "q.dat", RRel: "q.dat", R: at(7, 300), Status: syncer.DeletedLeft},
		{Key: "r.dat", Rel: "r.dat", LRel: "r.dat", L: at(7, 300), Status: syncer.NewLeft},
	}
	// the baseline holds the local state of the gone files at the last sync
	base := map[string]*syncer.Info{"a.txt": at(10, 100), "old/x.csv": at(5, 200), "old/y.csv": at(5, 200),
		"p.dat": at(7, 300), "q.dat": at(7, 300)}
	for i := range items {
		if b, ok := base[items[i].Key]; ok {
			items[i].Base = &syncer.BaseEntry{L: *b, R: *items[i].R}
		}
	}
	renames := func(dec Decision) map[string]string {
		out := map[string]string{}
		for _, it := range dec.Todo {
			if it.Action == syncer.RenameRight || it.Action == syncer.RenameLeft {
				out[it.From] = it.Rel
			}
		}
		return out
	}
	dec := Plan(items, Up, false)
	got := renames(dec)
	want := map[string]string{"a.txt": "b.txt", "old/x.csv": "new/x.csv", "old/y.csv": "new/y.csv"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("up: renames %v, want %v", got, want)
	}
	for _, it := range dec.Todo {
		if it.Rel == "r.dat" && it.Action != syncer.ToRight {
			t.Errorf("ambiguous r.dat: action %d", it.Action)
		}
	}
	if len(dec.Forget) != 2 { // p.dat and q.dat, deletions are off
		t.Errorf("forget %d, want 2", len(dec.Forget))
	}
	if s := Summarize(dec); s.RenameServer != 3 || s.Upload != 1 {
		t.Errorf("summary %+v", s)
	}
	// "down" ignores local renames: the server mirrors nothing back
	if got := renames(Plan(items, Down, false)); len(got) != 0 {
		t.Errorf("down follows local renames: %v", got)
	}
}

// A local rename renames the server file, it is not uploaded a second time
// and the old name does not stay behind, also with deletions off.
func TestUpFollowsLocalRename(t *testing.T) {
	e := newEnv(t)
	e.writeLocal("results/a.txt", "content of a")
	en := e.engine(e.link(Up, false))
	e.eventually("upload", func() bool { return e.readRemote("results/a.txt") == "content of a" })
	e.eventually("idle", func() bool { s := e.state(en); return s.Phase == Idle && s.Waiting == 0 })

	if err := os.Rename(filepath.Join(e.local, "results", "a.txt"), filepath.Join(e.local, "results", "b.txt")); err != nil {
		t.Fatal(err)
	}
	e.eventually("rename on the server", func() bool {
		return e.readRemote("results/b.txt") == "content of a" && e.readRemote("results/a.txt") == "<missing>"
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	renamed := false
	for _, ev := range e.events {
		renamed = renamed || strings.Contains(ev.Text, "renamed on the server results/a.txt → results/b.txt")
		if strings.HasPrefix(ev.Text, "uploaded results/b.txt") {
			t.Errorf("uploaded instead of renamed: %s", ev.Text)
		}
	}
	if !renamed {
		t.Error("no rename in the log")
	}
}

// A new file with the same size and time but other content is not taken for
// a rename: it is uploaded and the old server file stays (deletions are off).
func TestUpRenameChecksContent(t *testing.T) {
	e := newEnv(t)
	e.writeLocal("a.txt", "aaaa")
	en := e.engine(e.link(Up, false))
	e.eventually("upload", func() bool { return e.readRemote("a.txt") == "aaaa" })
	e.eventually("idle", func() bool { s := e.state(en); return s.Phase == Idle && s.Waiting == 0 })

	old := filepath.Join(e.local, "a.txt")
	st, err := os.Stat(old)
	if err != nil {
		t.Fatal(err)
	}
	nw := filepath.Join(e.local, "c.txt")
	tmp := filepath.Join(t.TempDir(), "c.txt") // written outside, moved in with its final time
	if err := os.WriteFile(tmp, []byte("cccc"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(tmp, st.ModTime(), st.ModTime())
	os.Remove(old)
	if err := os.Rename(tmp, nw); err != nil {
		t.Fatal(err)
	}
	e.eventually("upload of c.txt", func() bool { return e.readRemote("c.txt") == "cccc" })
	if got := e.readRemote("a.txt"); got != "aaaa" {
		t.Errorf("old server file: %q", got)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	checked := false
	for _, ev := range e.events {
		checked = checked || strings.Contains(ev.Text, "copied c.txt, its content differs from a.txt")
		if strings.HasPrefix(ev.Text, "renamed") {
			t.Errorf("log claims a rename: %s", ev.Text)
		}
	}
	if !checked {
		t.Error("the content check did not run (the files were not paired)")
	}
}

// "down" follows a rename on the server.
func TestDownFollowsServerRename(t *testing.T) {
	e := newEnv(t)
	en := e.engine(e.link(Down, false))
	e.settled(en)
	want := e.readLocal("run.sh")
	if err := e.remote.Rename(e.root+"/run.sh", e.root+"/submit.sh"); err != nil {
		t.Fatal(err)
	}
	en.SyncNow("p")
	e.eventually("local rename", func() bool {
		return e.readLocal("submit.sh") == want && e.readLocal("run.sh") == "<missing>"
	})
}
