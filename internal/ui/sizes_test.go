package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/fsys"

	tea "github.com/charmbracelet/bubbletea"
)

// duServer answers du with out and exit code, other commands with nothing.
type duServer struct {
	out      string
	code     int
	commands []string
}

func (d *duServer) Run(_ context.Context, dir, command string, out io.Writer) (int, error) {
	d.commands = append(d.commands, dir+": "+command)
	if strings.HasPrefix(command, "du ") {
		io.WriteString(out, d.out)
		return d.code, nil
	}
	return 0, nil
}

func (d *duServer) Shell(string) tea.ExecCommand { return nil }

// Without a runner D walks the tree over SFTP: each directory gets the sum
// of its files, the footer the size of the directory.
func TestDirSizesWalk(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab", "ctrl+u")
	p := m.panes[1]
	var want int64
	es, _ := p.fs.ReadDir(demo.Home + "/project/data")
	for _, e := range es {
		want += e.Size
	}
	if got, ok := p.dirSize("data"); !ok || got != want || want == 0 {
		t.Fatalf("data: %d %v, want %d", got, ok, want)
	}
	total := p.sizes[p.cwd]
	if total <= want {
		t.Errorf("project %d, not more than data %d", total, want)
	}
	v := m.View()
	if !strings.Contains(v, humanSize(want)) || !strings.Contains(v, "entries · "+humanSize(total)) {
		t.Errorf("sizes not shown:\n%s", v)
	}
	if strings.Contains(m.status, "too small") || m.statusErr {
		t.Errorf("status %q", m.status)
	}
	// the directory below shows its sizes without another D
	press(t, m, "j", "enter") // data/ comes after ..
	if p.cwd != demo.Home+"/project/data" || !strings.Contains(m.View(), "entries · "+humanSize(want)) {
		t.Errorf("in %s the size is gone:\n%s", p.cwd, m.View())
	}
}

// On the server one du gives the sizes. Something the login shell prints
// first is skipped, names with spaces survive, exit code 1 tells that some
// directories could not be read.
func TestDirSizesDu(t *testing.T) {
	du := &duServer{out: "Welcome to cluster\n300\t.\x00120\t./data\x0080\t./a b/c d\x00", code: 1}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = du })
	press(t, m, "tab", "ctrl+u")
	dir := demo.Home + "/project"
	dus := slices.DeleteFunc(slices.Clone(du.commands), func(c string) bool { return strings.Contains(c, "mmlsquota") })
	if len(dus) != 1 || dus[0] != dir+": du -0 -b -d 3 -- . 2>/dev/null" {
		t.Fatalf("commands %q", du.commands)
	}
	p := m.panes[1]
	want := map[string]int64{dir: 300, dir + "/data": 120, dir + "/a b/c d": 80}
	for k, v := range want {
		if p.sizes[k] != v {
			t.Errorf("%s: %d, want %d", k, p.sizes[k], v)
		}
	}
	if !m.statusErr || !strings.Contains(m.status, "could not be read") {
		t.Errorf("status %q", m.status)
	}

	// a server without GNU du: ferry walks the tree itself
	du.out, du.code = "du: invalid option -- '0'\n", 1
	press(t, m, "ctrl+u")
	if n, _ := p.dirSize("data"); n == 120 || n == 0 {
		t.Errorf("data %d after the walk", n)
	}
}

// Ctrl+u twice stops it, the late result is dropped.
func TestDirSizesStop(t *testing.T) {
	m, _ := setup(t)
	m.Update(key("tab"))
	_, cmd := m.Update(key("ctrl+u"))
	if m.panes[1].sizing == nil || !strings.Contains(m.View(), "sizes …") {
		t.Fatalf("not running:\n%s", m.View())
	}
	press(t, m, "ctrl+u")
	if m.panes[1].sizing != nil || m.status != "sizes stopped" {
		t.Fatalf("not stopped: %q", m.status)
	}
	m.Update(cmd())
	if len(m.panes[1].sizes) != 0 {
		t.Errorf("result of the stopped run kept: %v", m.panes[1].sizes)
	}
}

// Sorting by size puts the directories with a size first, largest first,
// those without one after them, also in reverse.
func TestSortBySizeWithDirSizes(t *testing.T) {
	sizes := map[string]int64{"b": 10, "c": 30}
	dirSize := func(n string) (int64, bool) { s, ok := sizes[n]; return s, ok }
	es := []fsys.Entry{{Name: "a", IsDir: true}, {Name: "b", IsDir: true}, {Name: "c", IsDir: true}, {Name: "f", Size: 99}}
	for rev, want := range map[bool]string{false: "c b a f", true: "b c a f"} {
		slices.SortStableFunc(es, func(x, y fsys.Entry) int { return compareEntries(x, y, sortSize, rev, dirSize) })
		var names []string
		for _, e := range es {
			names = append(names, e.Name)
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("reverse %v: %s, want %s", rev, got, want)
		}
	}
}

// Locally the walk works too, and the footer shows the free space.
func TestDirSizesLocal(t *testing.T) {
	m, local := setup(t)
	os.MkdirAll(filepath.Join(local, "run", "out"), 0o755)
	os.WriteFile(filepath.Join(local, "run", "a.txt"), make([]byte, 1000), 0o644)
	os.WriteFile(filepath.Join(local, "run", "out", "b.nc"), make([]byte, 3000), 0o644)
	press(t, m, "ctrl+r", "ctrl+u")
	if n, _ := m.panes[0].dirSize("run"); n != 4000 {
		t.Errorf("run %d, want 4000", n)
	}
	if m.panes[0].total <= 0 || !strings.Contains(m.View(), " free") {
		t.Errorf("no free space shown, total %d:\n%s", m.panes[0].total, m.View())
	}
}
