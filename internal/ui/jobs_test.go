package ui

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"ferry/internal/config"
	"ferry/internal/demo"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeSlurm answers squeue, scontrol, scancel and sbatch like a cluster with
// the jobs in jobs.
type fakeSlurm struct {
	mu   sync.Mutex
	jobs []string          // squeue lines
	acct map[string]string // sacct lines by day ("0", "-1"), nil: no sacct
	ran  []string
	next int
}

func (f *fakeSlurm) Run(_ context.Context, dir, command string, out io.Writer) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, command)
	project := demo.Home + "/project"
	switch {
	case strings.HasPrefix(command, "sacct -X -n -P -u") && f.acct != nil:
		day := sacctDay.FindStringSubmatch(command)[1]
		io.WriteString(out, f.acct[day])
	case strings.HasPrefix(command, "sacct -X -n -P -j") && f.acct != nil:
		io.WriteString(out, "sacct: error: Invalid field requested: \"StdOut\"\n")
		return 1, nil
	case strings.HasPrefix(command, "squeue "):
		io.WriteString(out, strings.Join(f.jobs, "\n")+"\n")
	case strings.HasPrefix(command, "scontrol show job -o '101'"):
		fmt.Fprintf(out, "JobId=101 JobName=icon UserId=me(1000) JobState=RUNNING BatchHost=l10001 WorkDir=%s StdErr=%s/logs/%%x-%%j.err StdIn=/dev/null StdOut=logs/%%x-%%j.out\n", project, project)
	case strings.HasPrefix(command, "scontrol show job -o '102'"):
		fmt.Fprintf(out, "JobId=102 JobName=post UserId=me(1000) JobState=PENDING WorkDir=%s StdErr=%s/slurm-102.out StdOut=%s/slurm-102.out\n", project, project, project)
	case strings.HasPrefix(command, "scancel "):
		var keep []string
		for _, l := range f.jobs {
			id, _, _ := strings.Cut(l, "|")
			if !strings.Contains(command, "'"+id+"'") {
				keep = append(keep, l)
			}
		}
		f.jobs = keep
	case strings.HasPrefix(command, "sbatch "):
		if dir != project {
			io.WriteString(out, "sbatch: error: Unable to open file\n")
			return 1, nil
		}
		f.next++
		id := fmt.Sprint(200 + f.next)
		f.jobs = append(f.jobs, id+"|compute|"+strings.Fields(command)[1]+"|PENDING|0:00|1:00:00|1|(Priority)|"+project)
		io.WriteString(out, "Submitted batch job "+id+"\n")
	default:
		io.WriteString(out, "bash: "+command+": command not found\n")
		return 127, nil
	}
	return 0, nil
}

func (f *fakeSlurm) Shell(string) tea.ExecCommand { return nil }

func (f *fakeSlurm) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ran...)
}

func TestJobsListGoToOutputCancelSubmit(t *testing.T) {
	project := demo.Home + "/project"
	srv := &fakeSlurm{jobs: []string{
		"102|compute|post|PENDING|0:00|30:00|1|(Priority)|" + project,
		"101|compute|icon|RUNNING|1:02:03|8:00:00|4|l[10001-10004]|" + project,
	}}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	f := m.panes[1].fs
	f.MkdirAll(project + "/logs")
	w, _ := f.Create(project + "/logs/icon-101.out")
	w.Write([]byte("step 1\nstep 2\n"))
	w.Close()

	press(t, m, "ctrl+b")
	v := m.jobs
	if m.mode != modeJobs || v == nil || len(v.jobs) != 2 || v.jobs[v.cursor].id != "102" {
		t.Fatalf("J: mode %v, jobs %+v, status %q", m.mode, v, m.status)
	}
	if v.jobs[0].id != "101" {
		t.Errorf("jobs not in the order of their ids: %+v", v.jobs)
	}
	view := m.View()
	for _, want := range []string{"SLURM jobs on", "RUNNING", "l[10001-10004]", "(Priority)", "2 jobs: 1 running, 1 waiting"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}

	// o opens logs/icon-101.out (relative, with %x and %j) as a following tab
	press(t, m, "k", "o")
	if m.mode != modeViewer || m.viewer == nil || m.viewer.path != project+"/logs/icon-101.out" || !m.viewer.follow {
		t.Fatalf("o: mode %v, viewer %+v, status %q", m.mode, m.viewer, m.status)
	}
	if got := strings.Join(m.viewer.doc.Plain, "|"); got != "step 1|step 2" {
		t.Errorf("output %q", got)
	}
	press(t, m, "esc")
	if m.mode != modeJobs {
		t.Fatalf("Esc in the tab: mode %v, want the job list", m.mode)
	}

	// the output of a waiting job does not exist yet
	press(t, m, "j", "o")
	if !m.statusErr || !strings.Contains(m.status, "does not exist yet") {
		t.Errorf("o on the waiting job: %q", m.status)
	}

	// l goes to the directory of the output file, the cursor on it
	m.panes[1].cwd = demo.Home
	press(t, m, "k", "g")
	if m.mode != modeNormal || m.jobs != nil || m.active != 1 || m.panes[1].cwd != project+"/logs" || m.panes[1].currentName() != "icon-101.out" {
		t.Fatalf("l: mode %v, active %d, cwd %q, cursor %q, status %q", m.mode, m.active, m.panes[1].cwd, m.panes[1].currentName(), m.status)
	}
	// L of the waiting job: the file is not there yet, its directory is
	press(t, m, "ctrl+b", "j", "g")
	if m.mode != modeNormal || m.panes[1].cwd != project || m.statusErr || !strings.Contains(m.status, "slurm-102.out does not exist yet") {
		t.Fatalf("L on the waiting job: mode %v, cwd %q, status %q", m.mode, m.panes[1].cwd, m.status)
	}
	press(t, m, "ctrl+b")
	if m.mode != modeJobs || m.jobs.jobs[m.jobs.cursor].id != "102" {
		t.Fatalf("J again, the cursor on the newest job: mode %v, jobs %+v", m.mode, m.jobs)
	}

	// x cancels the job under the cursor after a question
	press(t, m, "x")
	if m.mode != modeConfirm || !strings.Contains(m.confirmText, "102 post") {
		t.Fatalf("x: mode %v, %q", m.mode, m.confirmText)
	}
	press(t, m, "y")
	if len(m.jobs.jobs) != 1 || m.jobs.jobs[0].id != "101" || m.mode != modeJobs {
		t.Fatalf("after scancel: %+v, mode %v, status %q", m.jobs.jobs, m.mode, m.status)
	}

	// s submits the file under the cursor of the server pane, the cursor goes to the new job
	for m.panes[1].currentName() != "run.sh" {
		m.panes[1].move(1)
	}
	press(t, m, "n")
	if m.mode != modeInput || m.input.Value() != "run.sh" {
		t.Fatalf("s: mode %v, value %q", m.mode, m.input.Value())
	}
	press(t, m, "enter")
	if m.status != "Submitted batch job 201" {
		t.Errorf("status %q", m.status)
	}
	v = m.jobs
	if len(v.jobs) != 2 || v.jobs[v.cursor].id != "201" {
		t.Fatalf("after sbatch: cursor %d on %+v", v.cursor, v.jobs)
	}

	// Enter goes to the directory of the job in the server pane
	m.panes[1].cwd = demo.Home
	press(t, m, "enter")
	if m.mode != modeNormal || m.jobs != nil || m.active != 1 || m.panes[1].cwd != project {
		t.Errorf("Enter: mode %v, active %d, cwd %q", m.mode, m.active, m.panes[1].cwd)
	}
	if cmds := srv.commands(); !strings.Contains(strings.Join(cmds, "\n"), "scancel '102'") {
		t.Errorf("commands: %q", cmds)
	}
}

func TestJobsTickRefreshesOnlyTheOpenList(t *testing.T) {
	srv := &fakeSlurm{}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	var ticks []*jobsView
	m.jobsTick = func(v *jobsView) tea.Cmd { ticks = append(ticks, v); return nil }
	press(t, m, "ctrl+b")
	if len(ticks) != 1 || !strings.Contains(m.View(), "no jobs today") {
		t.Fatalf("ticks %d, view:\n%s", len(ticks), m.View())
	}
	srv.mu.Lock()
	srv.jobs = []string{"7|short|a|RUNNING|0:01|10:00|1|n1|/tmp"}
	srv.mu.Unlock()
	old := m.jobs
	_, cmd := m.Update(jobsTickMsg{old})
	drive(t, m, cmd)
	if len(m.jobs.jobs) != 1 || len(ticks) != 2 {
		t.Fatalf("tick: jobs %+v, ticks %d", m.jobs.jobs, len(ticks))
	}
	press(t, m, "esc", "ctrl+b") // a tick of the closed list does nothing
	n := len(srv.commands())
	_, cmd = m.Update(jobsTickMsg{old})
	drive(t, m, cmd)
	if len(srv.commands()) != n {
		t.Errorf("a stale tick ran squeue")
	}
}

func TestJobsWithoutSlurm(t *testing.T) {
	m, _ := setupWith(t, func(_ *config.Config, o *Options) {
		o.Runners[1] = &fakeServer{} // answers squeue with nothing and exit 0
	})
	press(t, m, "ctrl+b")
	if m.mode != modeJobs {
		t.Fatalf("mode %v", m.mode)
	}
	m2, _ := setup(t) // the demo server runs no commands
	press(t, m2, "ctrl+b")
	if m2.mode != modeNormal || !m2.statusErr {
		t.Errorf("demo: mode %v, status %q", m2.mode, m2.status)
	}
}

func TestExpandSlurmPattern(t *testing.T) {
	f := map[string]string{"JobId": "124", "JobName": "icon", "UserId": "me(1000)", "ArrayJobId": "123", "ArrayTaskId": "7", "BatchHost": "l1"}
	for in, want := range map[string]string{
		"slurm-%j.out":      "slurm-124.out",
		"%x_%A_%a.log":      "icon_123_7.log",
		"/work/%u/%4a-%N.o": "/work/me/0007-l1.o",
		"100%%-%q":          "100%-%q",
		"plain.out":         "plain.out",
		"end%":              "end%",
	} {
		if got := expandSlurmPattern(in, f); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCompareJobIDs(t *testing.T) {
	if compareJobIDs("99", "100") >= 0 || compareJobIDs("123_2", "123_10") >= 0 || compareJobIDs("5", "5") != 0 {
		t.Error("job ids are not ordered by number")
	}
}

var sacctDay = regexp.MustCompile(`date -d '(-?\d+) days'`)

// J shows the jobs of today from sacct and squeue in the order of their
// ids, ← the day before (sacct only, asked once), x only cancels jobs that
// run or wait, o on an old job finds slurm-<id>.out and warns when a later
// run changed it.
func TestJobsDays(t *testing.T) {
	project := demo.Home + "/project"
	today := time.Now().Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	srv := &fakeSlurm{
		jobs: []string{"101|compute|icon|RUNNING|1:02:03|8:00:00|4|l[10001-10004]|" + project},
		acct: map[string]string{
			"0": "99|compute|prep|FAILED|00:00:05|01:00:00|1|l10001|1:0|" + today + "T00:10:00|" + project + "\n" +
				"100|compute|prep|COMPLETED|00:10:00|01:00:00|1|l10001|0:0|" + today + "T00:20:00|" + project + "\n" +
				"101|compute|icon|RUNNING|01:00:00|08:00:00|4|l[10001-10004]|0:0|Unknown|" + project + "\n",
			"-1": "90|compute|old|COMPLETED|00:10:00|01:00:00|1|l10002|0:0|" + yesterday + "T10:00:00|" + project + "\n",
		},
	}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	f := m.panes[1].fs
	w, _ := f.Create(project + "/slurm-90.out")
	w.Write([]byte("second run\n"))
	w.Close()

	press(t, m, "ctrl+b")
	v := m.jobs
	var ids []string
	for _, j := range v.jobs {
		ids = append(ids, j.id+" "+j.state)
	}
	if strings.Join(ids, ",") != "99 FAILED,100 COMPLETED,101 RUNNING" || v.jobs[v.cursor].id != "101" {
		t.Fatalf("today: %v, cursor %d", ids, v.cursor)
	}
	view := m.View()
	for _, want := range []string{"today", "exit 1", "1 failed"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}

	press(t, m, "left")
	if len(v.jobs) != 1 || v.jobs[0].id != "90" || !strings.Contains(m.View(), "yesterday") {
		t.Fatalf("yesterday: %+v\n%s", v.jobs, m.View())
	}
	press(t, m, "x")
	if !m.statusErr || !strings.Contains(m.status, "only jobs that run or wait") {
		t.Errorf("x on an ended job: %q", m.status)
	}
	press(t, m, "o")
	if m.mode != modeViewer || m.viewer == nil || m.viewer.path != project+"/slurm-90.out" {
		t.Fatalf("o on an old job: mode %v, status %q", m.mode, m.status)
	}
	if !m.statusErr || !strings.Contains(m.status, "changed after job 90 ended") {
		t.Errorf("no warning about the later run: %q", m.status)
	}
	press(t, m, "esc", "left", "right")
	n := strings.Count(strings.Join(srv.commands(), "\n"), `-S "$(date -d '-1 days'`)
	if n != 1 {
		t.Errorf("sacct asked %d times for yesterday, want once", n)
	}
	press(t, m, "right")
	if v.day != 0 || v.jobs[v.cursor].id != "101" {
		t.Errorf("back to today: day %d, cursor on %+v", v.day, v.jobs[v.cursor])
	}
}

// o on a NetCDF file shows its header (ncdump -h) in the output view, other
// files open as a tab.
func TestOpenNetCDFShowsHeader(t *testing.T) {
	project := demo.Home + "/project"
	srv := &fakeSlurm{}
	m, _ := setupWith(t, func(_ *config.Config, o *Options) { o.Runners[1] = srv })
	f := m.panes[1].fs
	w, _ := f.Create(project + "/out 1.nc")
	w.Write([]byte("CDF"))
	w.Close()
	press(t, m, "tab", "ctrl+r")
	m.panes[1].rebuild("out 1.nc")
	press(t, m, "o")
	if m.viewer == nil || m.viewer.tab || !strings.Contains(m.viewer.name, "ncdump -h 'out 1.nc'") {
		t.Fatalf("o on .nc: viewer %+v, status %q", m.viewer, m.status)
	}
	if cmds := srv.commands(); len(cmds) == 0 || cmds[len(cmds)-1] != "ncdump -h 'out 1.nc'" {
		t.Errorf("commands %q", cmds)
	}
	press(t, m, "esc")
	m.panes[1].rebuild("run.sh")
	press(t, m, "o")
	if m.viewer == nil || !m.viewer.tab {
		t.Errorf("o on run.sh: viewer %+v", m.viewer)
	}
}
