package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func contentHits(s *searchState) []string {
	var out []string
	for _, h := range s.hits {
		out = append(out, h.rel+":"+strconv.Itoa(h.line))
	}
	slices.Sort(out)
	return out
}

func TestContentSearchOnTheServerAndOpenAtTheLine(t *testing.T) {
	m, _ := setup(t)
	press(t, m, "tab", "ctrl+f", "tab") // Tab in the input: text in files
	if !strings.Contains(m.inputTitle, "Find text") {
		t.Fatalf("Tab did not switch: %q", m.inputTitle)
	}
	typeText(t, m, "SPECIES")
	press(t, m, "enter")
	want := []string{"config.json:1", "data/measurements.csv:1"}
	if got := contentHits(m.search); !slices.Equal(got, want) {
		t.Fatalf("hits %v, want %v", got, want)
	}
	if v := m.View(); !strings.Contains(v, "Lines containing") || !strings.Contains(v, "data/measurements.csv:1") {
		t.Fatalf("result list:\n%s", v)
	}
	for m.search.hits[m.search.cursor].rel != "data/measurements.csv" {
		press(t, m, "j")
	}
	press(t, m, "o")
	v := m.viewer
	if v == nil || v.name != "measurements.csv" {
		t.Fatalf("o did not open the file (mode %v, status %q)", m.mode, m.status)
	}
	if v.search != "SPECIES" || v.match < 0 {
		t.Fatalf("the text is not marked: search %q match %d", v.search, v.match)
	}
	if m.panes[1].currentName() != "measurements.csv" {
		t.Errorf("pane cursor on %q", m.panes[1].currentName())
	}

	// F again keeps the content mode and the text
	press(t, m, "esc", "ctrl+f")
	if !strings.Contains(m.inputTitle, "Find text") || m.input.Value() != "SPECIES" {
		t.Fatalf("second F: %q %q", m.inputTitle, m.input.Value())
	}
}

func TestContentSearchLocalSkipsBinaryAndGit(t *testing.T) {
	m, local := setup(t)
	os.MkdirAll(filepath.Join(local, "src"), 0o755)
	os.MkdirAll(filepath.Join(local, ".git"), 0o755)
	os.WriteFile(filepath.Join(local, "src", "model.R"), []byte("x <- 1\n# bee Forage rate\ny <- 2\nforage()\n"), 0o644)
	os.WriteFile(filepath.Join(local, ".git", "index"), []byte("forage\n"), 0o644)
	os.WriteFile(filepath.Join(local, "data.bin"), []byte("forage\x00\x01\x02"), 0o644)
	m.searchContent = true
	press(t, m, "ctrl+f")
	typeText(t, m, "forage")
	press(t, m, "enter")
	want := []string{"src/model.R:2", "src/model.R:4"}
	if got := contentHits(m.search); !slices.Equal(got, want) {
		t.Fatalf("hits %v, want %v", got, want)
	}
}

// The grep output arrives in pieces, before it a login profile may print.
func TestGrepWriter(t *testing.T) {
	out := "Welcome\n" + searchMarker + "\x00" +
		"./a/run.sh\x003:srun python model.py\r\n" +
		"./b c.txt\x0012:\ttab: x\n"
	var hits []searchHit
	w := &grepWriter{add: func(h searchHit) bool { hits = append(hits, h); return true }}
	for i := 0; i < len(out); i += 5 {
		w.Write([]byte(out[i:min(i+5, len(out))]))
	}
	if len(hits) != 2 {
		t.Fatalf("hits %+v", hits)
	}
	if h := hits[0]; h.rel != "a/run.sh" || h.line != 3 || h.text != "srun python model.py" {
		t.Errorf("first %+v", h)
	}
	if h := hits[1]; h.rel != "b c.txt" || h.line != 12 || h.text != "tab: x" {
		t.Errorf("second %+v", h)
	}
}
