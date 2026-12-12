package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func hitNames(s *searchState) []string {
	var out []string
	for _, h := range s.hits {
		out = append(out, h.rel)
	}
	slices.Sort(out)
	return out
}

func TestSearchGlob(t *testing.T) {
	for in, want := range map[string]string{"out": "*out*", "*.NC": "*.nc", " run_?.sh ": "run_?.sh"} {
		if got := searchGlob(in); got != want {
			t.Errorf("searchGlob(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSearchServerFindsInSubdirectoriesAndGoesThere(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab", "ctrl+f")
	typeText(t, m, "DATA")
	press(t, m, "enter")
	if m.mode != modeSearch || m.search.running {
		t.Fatalf("mode %v, running %v", m.mode, m.search.running)
	}
	want := []string{"data", "data/Data.csv", "data/data.csv"}
	if got := hitNames(m.search); !slices.Equal(got, want) {
		t.Fatalf("hits %v, want %v", got, want)
	}
	if v := m.View(); !strings.Contains(v, "3 found") || !strings.Contains(v, "data/Data.csv") {
		t.Fatalf("result list:\n%s", v)
	}

	// Enter on data/data.csv: the pane goes to data/ with the cursor on it
	for m.search.hits[m.search.cursor].rel != "data/data.csv" {
		press(t, m, "j")
	}
	press(t, m, "enter")
	p := m.panes[1]
	if m.mode != modeNormal || !strings.HasSuffix(p.cwd, "/project/data") || p.currentName() != "data.csv" {
		t.Fatalf("Enter: mode %v, cwd %q, cursor %q", m.mode, p.cwd, p.currentName())
	}

	// F again starts with the last pattern, a wildcard pattern matches whole names
	press(t, m, "backspace", "ctrl+f")
	if m.input.Value() != "DATA" {
		t.Fatalf("input = %q, want the last pattern", m.input.Value())
	}
	m.input.SetValue("*.sh")
	press(t, m, "enter")
	if got := hitNames(m.search); !slices.Equal(got, []string{"run.sh"}) {
		t.Fatalf("*.sh: %v", got)
	}

	// o opens the file as a tab
	press(t, m, "o")
	if m.viewer == nil || m.viewer.name != "run.sh" {
		t.Fatalf("o did not open run.sh (mode %v)", m.mode)
	}
}

func TestSearchLocalNothingFoundAndEsc(t *testing.T) {
	m, local := setup(t)
	os.MkdirAll(filepath.Join(local, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(local, "a", "b", "Result_1.nc"), []byte("x"), 0o644)
	press(t, m, "ctrl+f")
	typeText(t, m, "*.nc")
	press(t, m, "enter")
	if got := hitNames(m.search); !slices.Equal(got, []string{"a/b/Result_1.nc"}) {
		t.Fatalf("local hits %v", got)
	}
	press(t, m, "ctrl+f")
	m.input.SetValue("nothing-like-this")
	press(t, m, "enter")
	if len(m.search.hits) != 0 || !strings.Contains(m.View(), "nothing found") {
		t.Fatalf("hits %v\n%s", hitNames(m.search), m.View())
	}
	press(t, m, "esc")
	if m.mode != modeNormal {
		t.Fatalf("Esc: mode %v", m.mode)
	}
}

// The find output arrives in pieces that split records and even the marker.
func TestFindWriterParsesWhileItArrives(t *testing.T) {
	out := "module loaded\n" + searchMarker + "\x00" +
		"data\x00d\x004096\x001762000000.5\x00" +
		"data/a b.csv\x00f\x0012\x001762000001.0\x00"
	var hits []searchHit
	w := &findWriter{add: func(h searchHit) bool { hits = append(hits, h); return true }}
	for i := 0; i < len(out); i += 7 {
		w.Write([]byte(out[i:min(i+7, len(out))]))
		if i < 20 && len(hits) > 0 {
			t.Fatal("hit before the marker")
		}
	}
	if !w.started || len(hits) != 2 {
		t.Fatalf("started %v hits %+v", w.started, hits)
	}
	if !hits[0].isDir || hits[1].rel != "data/a b.csv" || hits[1].size != 12 || hits[1].modTime.Unix() != 1762000001 {
		t.Fatalf("hits %+v", hits)
	}
	w2 := &findWriter{add: func(searchHit) bool { return true }}
	w2.Write([]byte("bash: find: command not found"))
	if w2.started {
		t.Fatal("output without the marker counted as a result")
	}
}

// Hits reach the list in batches while the walk still runs.
func TestSearchShowsHitsWhileRunning(t *testing.T) {
	m, local := setup(t)
	for i := range 30 {
		d := filepath.Join(local, "d"+string(rune('a'+i%26))+strings.Repeat("x", i/26))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "hit.txt"), []byte("x"), 0o644)
	}
	press(t, m, "ctrl+f")
	m.input.SetValue("hit")
	_, cmd := m.Update(key("enter"))
	if !m.search.running {
		t.Fatal("search not running")
	}
	// feed messages one by one until the first batch with hits arrives
	for cmd != nil && len(m.search.hits) == 0 {
		msg := cmd()
		if msg == nil {
			break
		}
		_, cmd = m.Update(msg)
	}
	if len(m.search.hits) == 0 {
		t.Fatal("no hits arrived")
	}
	drive(t, m, cmd)
	if m.search.running || len(m.search.hits) != 30 {
		t.Fatalf("running %v, %d hits, want 30", m.search.running, len(m.search.hits))
	}
	if !strings.Contains(m.View(), "30 found") {
		t.Fatalf("view:\n%s", m.View())
	}
}

func TestSearchStopsAtMaxHits(t *testing.T) {
	sink := &searchSink{stop: func() {}}
	for range maxSearchHits {
		if !sink.add(searchHit{}) {
			t.Fatal("full too early")
		}
	}
	if sink.add(searchHit{}) || !sink.cut {
		t.Fatal("no stop after maxSearchHits")
	}
}
