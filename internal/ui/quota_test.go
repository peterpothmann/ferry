package ui

import (
	"context"
	"io"
	"strings"
	"testing"

	"ferry/internal/config"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// mmlsquota output of a GPFS cluster, made-up numbers
const sampleQuota = `                         Block Limits                                               |     File Limits
Filesystem Fileset    type             KB      quota      limit   in_doubt    grace |    files   quota    limit in_doubt    grace  Remarks
gpfs1      data_lab   USR        51200000          0          0          0     none |     3100       0        0        0     none
gpfs1      ocean      USR        40000000   83886080  104857600          0     none |   120000 5242880 10485760        0     none
gpfs1      work       USR      1200000000 107374182400 858993459200          0     none |   150000       0        0        0     none
`

func TestParseMmlsquota(t *testing.T) {
	es := parseMmlsquota(sampleQuota)
	if len(es) != 3 {
		t.Fatalf("%+v", es)
	}
	s := es[1]
	if s.name != "ocean" || s.used != 40000000*1024 || s.soft != 83886080*1024 || s.files != 120000 || s.fsoft != 5242880 {
		t.Errorf("ocean: %+v", s)
	}
	// without filesets, with a grace of two words
	es = parseMmlsquota("Filesystem type KB quota limit in_doubt grace | files quota limit in_doubt grace\nhome USR 900 1000 2000 0 7 days | 10 0 0 0 none\n")
	if len(es) != 1 || es[0].name != "home" || es[0].soft != 1000*1024 {
		t.Errorf("no filesets: %+v", es)
	}
}

func TestQuotaForPath(t *testing.T) {
	es := parseMmlsquota(sampleQuota)
	for dir, want := range map[string]string{
		"/work/me/evaporation": "work",
		"/data/lab/x":          "data_lab",
		"/data/ocean/runs":     "ocean",
		"/home/me":             "",
	} {
		e, ok := quotaFor(es, dir)
		if (want == "") == ok || e.name != want {
			t.Errorf("%s: %q %v, want %q", dir, e.name, ok, want)
		}
	}
}

type quotaServer struct {
	out   string
	asked int
}

func (q *quotaServer) Run(_ context.Context, _, command string, out io.Writer) (int, error) {
	if strings.HasPrefix(command, "mmlsquota") {
		q.asked++
		io.WriteString(out, q.out)
		return 0, nil
	}
	return 127, nil
}
func (q *quotaServer) Shell(string) tea.ExecCommand { return nil }

// The footer of the server pane shows the quota of the fileset instead of
// the free space, red from 90 %. mmlsquota runs once, not for every
// directory.
func TestQuotaInFooter(t *testing.T) {
	srv := &quotaServer{out: strings.Replace(sampleQuota, "ocean ", "home  ", 1)}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "quota 38.1 GB of 80.0 GB") {
		t.Fatalf("no quota in the footer:\n%s", view)
	}
	press(t, m, "tab", "j", "enter") // into data/
	if srv.asked != 1 {
		t.Errorf("mmlsquota ran %d times", srv.asked)
	}
	if _, full := m.quotaText("/home/demo"); full {
		t.Error("48 % counts as full")
	}
	m.quota.entries[1].used = m.quota.entries[1].soft
	if _, full := m.quotaText("/home/demo"); !full {
		t.Error("100 % does not count as full")
	}
	// the number of files is the tighter limit
	m.quota.entries[1].used, m.quota.entries[1].files = 0, 5000000
	if text, full := m.quotaText("/home/demo"); text != "quota 5.0M of 5.2M files" || !full {
		t.Errorf("files: %q %v", text, full)
	}
}

func TestShortCount(t *testing.T) {
	for n, want := range map[int64]string{999: "999", 4893: "4893", 145480: "145k", 5242880: "5.2M"} {
		if got := shortCount(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}
