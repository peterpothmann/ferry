package transfer

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"ferry/internal/demo"
	"ferry/internal/fsys"
)

func TestWindowsSafeName(t *testing.T) {
	cases := map[string]string{
		"normal.txt":   "normal.txt",
		"plot:v2?.txt": "plot_v2_.txt",
		`a\b`:          "a_b",
		"trailing.":    "trailing._",
		"CON":          "_CON",
		"nul.txt":      "_nul.txt",
		"console.txt":  "console.txt",
	}
	for in, want := range cases {
		if got := WindowsSafeName(in); got != want {
			t.Errorf("WindowsSafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// winLocal pretends the local disk follows Windows rules, so the test checks
// name mapping on every OS.
type winLocal struct{ fsys.Local }

func (winLocal) IsWindows() bool { return true }

func newRemote(t *testing.T) *fsys.Remote {
	t.Helper()
	c, err := demo.Client(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return fsys.NewRemote(c, "demo")
}

func listTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out
}

func TestDownloadAdaptsNamesForWindows(t *testing.T) {
	remote := newRemote(t)
	dst := t.TempDir()
	job := Job{Src: remote, Dst: winLocal{}, Sources: []string{demo.Home + "/project/data"}, DstDir: dst}
	res := Run(context.Background(), job, nil)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	want := []string{".", "data", "data/Data.csv", "data/data~2.csv", "data/measurements.csv", "data/plot_v2_.txt"}
	if got := listTree(t, dst); !reflect.DeepEqual(got, want) {
		t.Errorf("tree = %v\nwant %v", got, want)
	}
	if len(res.Renamed) != 2 {
		t.Errorf("Renamed = %v, want 2 entries", res.Renamed)
	}
	if res.Files != 4 {
		t.Errorf("Files = %d, want 4", res.Files)
	}
}

func TestUploadUsesForwardSlashes(t *testing.T) {
	remote := newRemote(t)
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "lauf", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "lauf", "sub", "x.txt"), []byte("hallo"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := Job{Src: fsys.NewLocal(), Dst: remote, Sources: []string{filepath.Join(src, "lauf")}, DstDir: demo.Home}
	if res := Run(context.Background(), job, nil); res.Err != nil {
		t.Fatal(res.Err)
	}
	f, err := remote.Open(demo.Home + "/lauf/sub/x.txt")
	if err != nil {
		t.Fatalf("remote file missing: %v", err)
	}
	defer f.Close()
	buf := make([]byte, 16)
	n, _ := f.Read(buf)
	if string(buf[:n]) != "hallo" {
		t.Errorf("content = %q", buf[:n])
	}
}

func TestMoveDeletesSource(t *testing.T) {
	remote := newRemote(t)
	dst := t.TempDir()
	src := demo.Home + "/project/run.sh"
	job := Job{Src: remote, Dst: fsys.NewLocal(), Sources: []string{src}, DstDir: dst, Move: true}
	res := Run(context.Background(), job, nil)
	if res.Err != nil || !res.Removed {
		t.Fatalf("err=%v removed=%v", res.Err, res.Removed)
	}
	if _, err := remote.Stat(src); err == nil {
		t.Error("source still exists after move")
	}
	if _, err := os.Stat(filepath.Join(dst, "run.sh")); err != nil {
		t.Error(err)
	}
}

func TestConflicts(t *testing.T) {
	remote := newRemote(t)
	job := Job{Src: fsys.NewLocal(), Dst: remote, Sources: []string{filepath.Join("x", "project"), filepath.Join("x", "neu")}, DstDir: demo.Home}
	if got := Conflicts(job); !reflect.DeepEqual(got, []string{"project"}) {
		t.Errorf("Conflicts = %v", got)
	}
}

func TestCancel(t *testing.T) {
	remote := newRemote(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := Run(ctx, Job{Src: remote, Dst: fsys.NewLocal(), Sources: []string{demo.Home + "/project"}, DstDir: t.TempDir()}, nil)
	if res.Err == nil {
		t.Error("expected error after cancel")
	}
}

// An upload that the connection broke off goes on: complete files are left
// alone, a half-written one is copied again.
func TestSkipSameResumesAnInterruptedCopy(t *testing.T) {
	remote := newRemote(t)
	src := filepath.Join(t.TempDir(), "run")
	os.MkdirAll(src, 0o755)
	for _, n := range []string{"a.nc", "b.nc", "c.nc"} {
		os.WriteFile(filepath.Join(src, n), []byte("data of "+n), 0o644)
	}
	job := Job{Src: fsys.NewLocal(), Dst: remote, Sources: []string{src}, DstDir: demo.Home}
	if res := Run(context.Background(), job, nil); res.Err != nil {
		t.Fatal(res.Err)
	}
	half := demo.Home + "/run/b.nc"
	w, _ := remote.Create(half) // as the break left it: shorter, without the time of the source
	w.Write([]byte("da"))
	w.Close()

	job.SkipSame = true
	res := Run(context.Background(), job, nil)
	if res.Err != nil || res.Files != 1 || res.Skipped != 2 {
		t.Fatalf("resume: %d copied, %d skipped, %v", res.Files, res.Skipped, res.Err)
	}
	r, _ := remote.Open(half)
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "data of b.nc" {
		t.Errorf("b.nc = %q", b)
	}
}

// A move whose first source was moved and deleted before the break goes on
// with the others.
func TestSkipSameMoveWithASourceGone(t *testing.T) {
	remote := newRemote(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	os.WriteFile(b, []byte("b"), 0o644)
	job := Job{Src: fsys.NewLocal(), Dst: remote, Sources: []string{a, b}, DstDir: demo.Home, Move: true, SkipSame: true}
	res := Run(context.Background(), job, nil)
	if res.Err != nil || res.Files != 1 || !res.Removed {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Errorf("b.txt still there: %v", err)
	}
}
