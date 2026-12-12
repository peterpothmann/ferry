package syncer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/demo"
	"ferry/internal/fsys"
	"ferry/internal/transfer"
)

// winLocal makes the local disk follow Windows rules on every OS.
type winLocal struct{ fsys.Local }

func (winLocal) IsWindows() bool { return true }

type env struct {
	t      *testing.T
	pair   Pair
	base   *Baseline
	backup string
	local  string
	remote *fsys.Remote
}

func newEnv(t *testing.T) *env {
	t.Helper()
	c, err := demo.Client(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	remote := fsys.NewRemote(c, "demo")
	local := t.TempDir()
	e := &env{t: t, local: local, remote: remote, backup: t.TempDir()}
	e.pair = Pair{Left: winLocal{}, Right: remote, LeftRoot: local, RightRoot: demo.Home + "/project", Ignore: []string{".git"}}
	e.base, err = LoadBaseline(t.TempDir(), "demo", local, e.pair.RightRoot)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) compare() map[string]Item {
	e.t.Helper()
	items, err := Compare(context.Background(), e.pair, e.base, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	m := map[string]Item{}
	for _, it := range items {
		m[it.Rel] = it
	}
	return m
}

func (e *env) apply(m map[string]Item) ApplyResult {
	e.t.Helper()
	var items []Item
	for _, it := range m {
		items = append(items, it)
	}
	return Apply(context.Background(), e.pair, items, e.base, &Backup{Dir: e.backup}, nil)
}

func (e *env) writeLocal(rel, content string, mtime time.Time) {
	e.t.Helper()
	p := filepath.Join(e.local, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) writeRemote(rel, content string) {
	e.t.Helper()
	w, err := e.remote.Create(e.pair.rightPath(rel))
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := io.WriteString(w, content); err != nil {
		e.t.Fatal(err)
	}
	w.Close()
}

func (e *env) readLocal(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.local, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func expect(t *testing.T, m map[string]Item, rel string, s Status, a Action) {
	t.Helper()
	it, ok := m[rel]
	if !ok {
		t.Errorf("%s: missing from comparison", rel)
		return
	}
	if it.Status != s || it.Action != a {
		t.Errorf("%s: status %d action %d (%s), want status %d action %d", rel, it.Status, it.Action, it.Reason, s, a)
	}
}

func TestFirstSyncThenChanges(t *testing.T) {
	e := newEnv(t)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)

	// local file with the same name as a server file, but different content
	e.writeLocal("config.json", `{"steps":1}`, old)
	e.writeLocal("local-only.txt", "hi", old)

	m := e.compare()
	expect(t, m, "run.sh", NewRight, ToLeft)
	expect(t, m, "local-only.txt", NewLeft, ToRight)
	expect(t, m, "config.json", Conflict, Skip) // no history: never guess
	// server names Windows rejects get the local names a copy would give them
	expect(t, m, "data/plot_v2_.txt", NewRight, ToLeft)
	expect(t, m, "data/Data.csv", NewRight, ToLeft)
	expect(t, m, "data/data~2.csv", NewRight, ToLeft)

	if r := e.apply(m); len(r.Failed) > 0 || r.Err != nil {
		t.Fatalf("apply: %+v", r)
	}
	if e.readLocal("run.sh") == "" {
		t.Error("run.sh not downloaded")
	}
	if e.readLocal("config.json") != `{"steps":1}` {
		t.Error("conflict was applied without a decision")
	}

	// second comparison: everything synced is equal now
	m = e.compare()
	expect(t, m, "run.sh", Equal, Skip)
	expect(t, m, "local-only.txt", Equal, Skip)
	expect(t, m, "data/plot_v2_.txt", Equal, Skip)
	expect(t, m, "data/data~2.csv", Equal, Skip)
	if e.readLocal("data/data~2.csv") != "a,b\n3,4\n" {
		t.Error("data~2.csv should hold the server's data.csv")
	}

	// change one file on each side, both sides of a third, delete a fourth
	e.writeLocal("run.sh", "#!/bin/bash\necho changed locally with more text\n", time.Now())
	e.writeRemote("model.py", "print('changed on server, longer content')\n")
	e.writeLocal("README.md", "local edit, a bit longer\n", time.Now())
	e.writeRemote("README.md", "server edit\n")
	if err := e.remote.Remove(e.pair.rightPath("local-only.txt")); err != nil {
		t.Fatal(err)
	}

	m = e.compare()
	expect(t, m, "run.sh", ChangedLeft, ToRight)
	expect(t, m, "model.py", ChangedRight, ToLeft)
	expect(t, m, "README.md", Conflict, Skip)
	expect(t, m, "local-only.txt", DeletedRight, DeleteLeft)

	it := m["README.md"]
	it.Action = KeepBoth
	m["README.md"] = it
	if r := e.apply(m); len(r.Failed) > 0 || r.Err != nil {
		t.Fatalf("apply: %+v", r)
	}

	if _, err := os.Stat(filepath.Join(e.local, "local-only.txt")); err == nil {
		t.Error("local-only.txt should be deleted locally")
	}
	if got := e.readLocal("model.py"); !strings.Contains(got, "changed on server") {
		t.Errorf("model.py = %q", got)
	}
	// backups of the overwritten server file and the deleted local file
	for _, p := range []string{"server/run.sh", "local/local-only.txt", "local/model.py"} {
		if _, err := os.Stat(filepath.Join(e.backup, filepath.FromSlash(p))); err != nil {
			t.Errorf("backup %s missing: %v", p, err)
		}
	}
	// keep both: server version as conflict copy, local version on both sides
	matches, _ := filepath.Glob(filepath.Join(e.local, "README.conflict-*.md"))
	if len(matches) != 1 {
		t.Fatalf("conflict copies: %v", matches)
	}
	if b, _ := os.ReadFile(matches[0]); string(b) != "server edit\n" {
		t.Errorf("conflict copy = %q", b)
	}

	m = e.compare()
	for _, rel := range []string{"run.sh", "model.py", "README.md"} {
		expect(t, m, rel, Equal, Skip)
	}
}

// Copying a folder with "c" and comparing afterwards must show it as equal,
// including the names the copy adapted for Windows.
func TestCopiedFolderIsEqual(t *testing.T) {
	e := newEnv(t)
	res := transfer.Run(context.Background(), transfer.Job{
		Src: e.remote, Dst: winLocal{}, Sources: []string{e.pair.RightRoot + "/data"}, DstDir: e.local,
	}, nil)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	m := e.compare()
	for rel, it := range m {
		if strings.HasPrefix(rel, "data/") && it.Status != Equal {
			t.Errorf("%s: status %d (%s), want equal", rel, it.Status, it.Reason)
		}
	}
	if it := m["data/plot_v2_.txt"]; !strings.Contains(it.Reason, "plot:v2?.txt") {
		t.Errorf("reason does not name the server file: %q", it.Reason)
	}

	// a change on the server goes to the adapted local name
	e.writeRemote("data/plot:v2?.txt", "changed on the server, longer\n")
	m = e.compare()
	expect(t, m, "data/plot_v2_.txt", ChangedRight, ToLeft)
	if r := e.apply(m); len(r.Failed) > 0 {
		t.Fatal(r.Failed)
	}
	if got := e.readLocal("data/plot_v2_.txt"); got != "changed on the server, longer\n" {
		t.Errorf("local copy = %q", got)
	}
}

func TestWindowsNamesMatchCopy(t *testing.T) {
	got := transfer.WindowsNames([]string{"data.csv", "Data.csv", "plot:v2?.txt", "CON"})
	want := map[string]string{"Data.csv": "Data.csv", "data.csv": "data~2.csv", "plot:v2?.txt": "plot_v2_.txt", "CON": "_CON"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s → %s, want %s", k, got[k], v)
		}
	}
}

// A file that changes between comparison and apply must not be overwritten.
func TestApplyRefusesChangedTarget(t *testing.T) {
	e := newEnv(t)
	m := e.compare()
	e.apply(m) // initial download
	e.writeLocal("run.sh", "local change, long enough to differ\n", time.Now())
	m = e.compare()
	expect(t, m, "run.sh", ChangedLeft, ToRight)

	e.writeRemote("run.sh", "a job wrote this meanwhile\n")
	r := e.apply(m)
	if len(r.Failed) != 1 || !strings.Contains(r.Failed[0], ErrChanged.Error()) {
		t.Fatalf("failed = %v", r.Failed)
	}
	f, _ := e.remote.Open(e.pair.rightPath("run.sh"))
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "a job wrote this meanwhile\n" {
		t.Errorf("server file overwritten: %q", b)
	}
}

func TestBaselinePersists(t *testing.T) {
	dir := t.TempDir()
	b, _ := LoadBaseline(dir, "h", "L", "R")
	b.Files["x"] = BaseEntry{L: Info{1, 2}, R: Info{1, 3}}
	if err := b.Save(); err != nil {
		t.Fatal(err)
	}
	b2, err := LoadBaseline(dir, "h", "L", "R")
	if err != nil || b2.Files["x"].R.MTime != 3 {
		t.Fatalf("reload: %+v %v", b2, err)
	}
	b3, _ := LoadBaseline(dir, "h", "L", "other")
	if len(b3.Files) != 0 {
		t.Error("different pair shares baseline")
	}
}

func TestParseFind(t *testing.T) {
	out := []byte("Welcome to the cluster!\n" + marker + "\x00a.txt\x0012\x001730000000.5\x00.git/x\x001\x001\x00sub/b c.sh\x003\x001730000001.0\x00")
	es, ok := parseFind(out, ignorer{".git"})
	if !ok || len(es) != 2 || es[1].rel != "sub/b c.sh" || es[0].info.MTime != 1730000000 {
		t.Fatalf("got %+v ok=%v", es, ok)
	}
	if _, ok := parseFind([]byte("no marker"), nil); ok {
		t.Error("output without marker accepted")
	}
}

func TestParseSHA256(t *testing.T) {
	h := strings.Repeat("a", 64)
	got := parseSHA256("motd\n" + marker + "\n" + h + "  dir/file name.txt\n\\" + h + "  weird\\nname\n")
	if len(got) != 1 || got["dir/file name.txt"] != h {
		t.Errorf("got %v", got)
	}
}

func TestConflictName(t *testing.T) {
	ts := time.Date(2026, 11, 4, 15, 30, 0, 0, time.UTC)
	if got := ConflictName("data/x.csv", ts); got != "data/x.conflict-20261104-153000.csv" {
		t.Error(got)
	}
	if got := ConflictName(".bashrc", ts); got != ".bashrc.conflict-20261104-153000" {
		t.Error(got)
	}
}

func TestPruneBackups(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"20260101-000000", "20260102-000000", "20260103-000000"} {
		os.MkdirAll(filepath.Join(root, n), 0o755)
	}
	if err := PruneBackups(root, 2); err != nil {
		t.Fatal(err)
	}
	des, _ := os.ReadDir(root)
	if len(des) != 2 || des[0].Name() != "20260102-000000" {
		t.Errorf("left %v", des)
	}
	if err := PruneBackups(filepath.Join(root, "missing"), 2); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}

// A target that changes while the data is transferred must survive, and no
// temporary file may stay behind.
func TestCopyChecksTargetBeforeRename(t *testing.T) {
	e := newEnv(t)
	e.writeLocal("run.sh", "local\n", time.Now())
	rp := e.pair.rightPath("run.sh")
	const job = "written by a job meanwhile\n"
	err := copyTo(context.Background(), e.pair.Left, e.remote, filepath.Join(e.local, "run.sh"), rp, func() error {
		e.writeRemote("run.sh", job)
		return ErrChanged
	})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	f, _ := e.remote.Open(rp)
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != job {
		t.Errorf("target = %q", b)
	}
	es, _ := e.remote.ReadDir(e.pair.RightRoot)
	for _, x := range es {
		if strings.HasSuffix(x.Name, ".part") {
			t.Errorf("leftover %s", x.Name)
		}
	}
}

// Backups of automatic links live below the root and are not pruned as runs.
func TestPruneKeepsOtherDirectories(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"auto", "20260101-000000", "20260102-000000"} {
		os.MkdirAll(filepath.Join(root, n), 0o755)
	}
	if err := PruneBackups(root, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "auto")); err != nil {
		t.Error("auto backups pruned")
	}
}
