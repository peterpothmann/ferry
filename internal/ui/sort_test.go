package ui

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ferry/internal/config"
)

// fileNames lists the files of pane p in display order, without "..".
func fileNames(p *pane) []string {
	var out []string
	for _, e := range p.entries {
		if e.Name != ".." {
			out = append(out, e.Name)
		}
	}
	return out
}

func sortFixture(t *testing.T, dir string) {
	t.Helper()
	now := time.Now()
	for i, f := range []struct {
		name string
		size int
	}{{"b.txt", 30}, {"a.csv", 10}, {"c.nc", 20}} {
		path := filepath.Join(dir, f.name)
		os.WriteFile(path, make([]byte, f.size), 0o644)
		at := now.Add(time.Duration(i) * time.Hour) // b oldest, c newest
		os.Chtimes(path, at, at)
	}
	os.Mkdir(filepath.Join(dir, "zdir"), 0o755)
}

func TestSortThisDirectoryAllAndReset(t *testing.T) {
	m, local := setup(t)
	sortFixture(t, local)
	sub := filepath.Join(local, "zdir")
	sortFixture(t, sub)
	press(t, m, "ctrl+r")
	p := m.panes[0]
	want := func(step string, names ...string) {
		t.Helper()
		if got := fileNames(p); !slices.Equal(got, names) {
			t.Fatalf("%s: %v, want %v", step, got, names)
		}
	}
	want("start", "zdir", "a.csv", "b.txt", "c.nc")

	press(t, m, "u", "s", "t") // size, this directory
	want("size", "zdir", "b.txt", "c.nc", "a.csv")
	press(t, m, "u", "s", "t") // again: reversed
	want("size reversed", "zdir", "a.csv", "c.nc", "b.txt")
	if s, own := m.cfg.SortFor(config.LocalHost, local); !own || s != "-size" {
		t.Fatalf("dir_sort: %q %v", s, own)
	}

	// the order is saved in the config file
	saved, err := config.LoadFile(m.cfg.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if s, own := saved.SortFor(config.LocalHost, local); !own || s != "-size" {
		t.Fatalf("saved dir_sort: %q %v", s, own)
	}

	// a subdirectory still has the order of all directories
	drive(t, m, m.load(0, sub, ""))
	want("subdirectory", "zdir", "a.csv", "b.txt", "c.nc")

	// date for all directories: the subdirectory follows, the parent keeps its own
	press(t, m, "u", "d", "a")
	want("date for all", "zdir", "c.nc", "a.csv", "b.txt")
	if m.cfg.Sort != "date" {
		t.Fatalf("sort = %q", m.cfg.Sort)
	}
	drive(t, m, m.load(0, local, ""))
	want("parent keeps its own", "zdir", "a.csv", "c.nc", "b.txt")
	if !p.sortOwn {
		t.Fatal("parent not marked as own order")
	}

	// x gives the parent the order of all directories back
	press(t, m, "u", "x")
	want("reset", "zdir", "c.nc", "a.csv", "b.txt")
	if _, own := m.cfg.SortFor(config.LocalHost, local); own {
		t.Fatal("x left the dir_sort entry")
	}
}

func TestSortConfigStartsBothPanes(t *testing.T) {
	m, local := setupWith(t, func(cfg *config.Config, o *Options) { cfg.Sort = "-name" })
	sortFixture(t, local)
	press(t, m, "ctrl+r")
	if got := fileNames(m.panes[0]); !slices.Equal(got, []string{"zdir", "c.nc", "b.txt", "a.csv"}) {
		t.Fatalf("sort = -name: %v", got)
	}
}
