package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Ctrl+b lists your SLURM jobs of one day on the server, like sacct: in the
// order of their job ids, the newest at the bottom, where the cursor starts.
// Today shows the jobs that ran since midnight (sacct, every jobsAcctEvery)
// and the jobs in squeue (every jobsEvery, also older ones that still wait
// or run). ← and → go to the day before and back, sacct is asked once for
// a past day. Enter goes to the directory of a job in the server pane, o
// follows its output file as a tab, O its error file, l goes to the
// directory of the output file with the cursor on it, L to the error file,
// x cancels the marked jobs (scancel) after a question, s submits a script
// (sbatch) in the directory of the server pane.

const (
	jobsEvery     = 10 * time.Second
	jobsAcctEvery = time.Minute
	slurmTimeout  = 30 * time.Second
	// %Z, the directory, comes last: it is the only field that may hold a "|"
	squeueCmd = `squeue -h -u "$USER" -o '%i|%P|%j|%T|%M|%l|%D|%R|%Z'`
	// WorkDir comes last for the same reason
	sacctFields = "JobID,Partition,JobName,State,Elapsed,Timelimit,NNodes,NodeList,ExitCode,End,WorkDir"
)

type slurmJob struct {
	id, partition, name, state, elapsed, limit, nodes string
	where                                             string // node list when running, reason when pending, exit code when failed
	dir                                               string
	end                                               time.Time // when it ended (sacct), zero while it runs
	live                                              bool      // in squeue: waits or runs
}

type jobsView struct {
	pane    int
	day     int             // 0 today, -1 yesterday, …
	jobs    []slurmJob      // what the list shows: the jobs of day
	shown   int             // the day jobs belongs to
	placed  bool            // the cursor went to the newest job once
	marked  map[string]bool // by job id, so marks survive a refresh
	cursor  int
	offset  int
	loading bool
	ticking bool
	focus   string // job id the cursor goes to after the next listing (sbatch)
	updated time.Time
	err     error

	squeue  []slurmJob // today: the last answer of squeue
	liveOK  bool       // squeue answered at least once
	acct    []slurmJob // today: the last answer of sacct
	acctAt  time.Time  // when sacct was asked for today
	acctErr error
	past    map[int][]slurmJob // past days, asked once
	pastErr map[int]error
}

type (
	jobsListMsg struct {
		v         *jobsView
		day       int
		jobs      []slurmJob // squeue
		err       error
		acct      []slurmJob
		acctAsked bool
		acctErr   error
	}
	jobsTickMsg struct{ v *jobsView }
	jobsDoneMsg struct {
		text  string
		err   error
		focus string
	}
	jobFileMsg struct {
		pane    int
		path    string
		jump    bool // go to the directory of the file instead of opening it
		missing bool // jump: the file is not there yet, its directory is
		warn    string
		err     error
	}
)

func defaultJobsTick(v *jobsView) tea.Cmd {
	return tea.Tick(jobsEvery, func(time.Time) tea.Msg { return jobsTickMsg{v} })
}

func (m *Model) openJobs() tea.Cmd {
	i := m.remotePane()
	switch {
	case i < 0:
		m.setErr(errors.New("SLURM jobs need a server, start ferry with a host (ferry cluster)"))
		return nil
	case m.runners[i] == nil:
		m.setErr(errors.New("SLURM jobs need commands on the server, this connection cannot run them"))
		return nil
	}
	m.jobs = &jobsView{pane: i, marked: map[string]bool{}, loading: true,
		past: map[int][]slurmJob{}, pastErr: map[int]error{}}
	m.mode = modeJobs
	return m.listJobs()
}

func (m *Model) closeJobs() {
	m.jobs = nil
	m.mode = modeNormal
}

// lockedBuffer collects stdout and stderr, which an SSH session writes from
// two goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// runText runs command on the server and returns what it printed. An exit
// code other than 0 is an error that carries the output.
func runText(r shell.Runner, dir, command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), slurmTimeout)
	defer cancel()
	var out lockedBuffer
	code, err := r.Run(ctx, dir, command, &out)
	text := strings.TrimSpace(out.String())
	switch {
	case err != nil:
		return text, err
	case code == 127:
		prog, _, _ := strings.Cut(command, " ")
		return text, fmt.Errorf("%s is not found on the server, is SLURM there? (%s)", prog, lastLine(text))
	case code != 0:
		if text == "" {
			return text, fmt.Errorf("exit %d", code)
		}
		return text, errors.New(lastLine(text))
	}
	return text, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

// listJobs asks for the jobs of the day shown: today squeue, and sacct when
// its last answer is older than jobsAcctEvery, a past day only sacct.
func (m *Model) listJobs() tea.Cmd {
	v := m.jobs
	r := m.runners[v.pane]
	day := v.day
	if day < 0 {
		return func() tea.Msg {
			acct, err := runSacct(r, day)
			return jobsListMsg{v: v, day: day, acct: acct, acctAsked: true, acctErr: err}
		}
	}
	askAcct := time.Since(v.acctAt) >= jobsAcctEvery
	return func() tea.Msg {
		msg := jobsListMsg{v: v, acctAsked: askAcct}
		out, err := runText(r, "/", squeueCmd)
		if err != nil {
			msg.err = fmt.Errorf("squeue: %w", err)
		} else {
			msg.jobs = parseSqueue(out)
		}
		if askAcct {
			msg.acct, msg.acctErr = runSacct(r, 0)
		}
		return msg
	}
}

// sacctCmd lists the jobs of day (0 today, -1 yesterday) that ran or
// waited on that day, one line each (-X: no job steps). The server's date
// gives midnight, in the time zone of the server.
func sacctCmd(day int, fields string) string {
	start := fmt.Sprintf(`"$(date -d '%d days' +%%F)T00:00:00"`, day)
	end := "now"
	if day < 0 {
		end = fmt.Sprintf(`"$(date -d '%d days' +%%F)T00:00:00"`, day+1)
	}
	return `sacct -X -n -P -u "$USER" -S ` + start + ` -E ` + end + ` -o ` + fields
}

// runSacct asks sacct for the jobs of day. An older sacct that does not
// know WorkDir is asked again without it.
func runSacct(r shell.Runner, day int) ([]slurmJob, error) {
	out, err := runText(r, "/", sacctCmd(day, sacctFields))
	if err != nil && strings.Contains(out, "WorkDir") {
		out, err = runText(r, "/", sacctCmd(day, strings.TrimSuffix(sacctFields, ",WorkDir")))
	}
	if err != nil {
		return nil, fmt.Errorf("sacct: %w", err)
	}
	return parseSacct(out), nil
}

func parseSqueue(out string) []slurmJob {
	var jobs []slurmJob
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(strings.TrimRight(l, "\r"), "|", 9)
		if len(f) < 9 {
			continue
		}
		jobs = append(jobs, slurmJob{id: f[0], partition: f[1], name: f[2], state: f[3], elapsed: f[4],
			limit: f[5], nodes: f[6], where: f[7], dir: f[8], live: true})
	}
	sortJobs(jobs)
	return jobs
}

// parseSacct reads the lines of sacct -P -o sacctFields (WorkDir may be
// missing). A failed job shows its exit code where a running one shows its
// nodes.
func parseSacct(out string) []slurmJob {
	var jobs []slurmJob
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(strings.TrimRight(l, "\r"), "|", 11)
		if len(f) < 10 {
			continue
		}
		state, _, _ := strings.Cut(f[3], " ") // "CANCELLED by 1234"
		j := slurmJob{id: f[0], partition: f[1], name: f[2], state: state, elapsed: f[4],
			limit: f[5], nodes: f[6], where: f[7]}
		if j.where == "None assigned" {
			j.where = ""
		}
		if t, err := time.ParseInLocation("2006-01-02T15:04:05", f[9], time.Local); err == nil {
			j.end = t
		}
		if code := f[8]; state != "RUNNING" && state != "PENDING" && code != "" && code != "0:0" {
			code = strings.TrimSuffix(code, ":0")
			if c, sig, ok := strings.Cut(code, ":"); ok && c == "0" {
				code = "signal " + sig
			} else {
				code = "exit " + code
			}
			j.where = code
		}
		if len(f) == 11 {
			j.dir = f[10]
		}
		jobs = append(jobs, j)
	}
	sortJobs(jobs)
	return jobs
}

// sortJobs puts the jobs in the order of their ids: the order they were
// submitted in.
func sortJobs(jobs []slurmJob) {
	slices.SortStableFunc(jobs, func(a, b slurmJob) int { return compareJobIDs(a.id, b.id) })
}

// mergeJobs puts the jobs of squeue over those of sacct: squeue is newer.
// A job that sacct saw running but squeue lists no more has ended, its
// final state comes with the next sacct.
func mergeJobs(acct, live []slurmJob, liveOK bool) []slurmJob {
	out := make([]slurmJob, 0, len(acct)+len(live))
	at := map[string]int{}
	for _, j := range acct {
		at[j.id] = len(out)
		out = append(out, j)
	}
	for _, j := range live {
		if i, ok := at[j.id]; ok {
			if j.dir == "" || j.dir == "(null)" {
				j.dir = out[i].dir
			}
			out[i] = j
		} else {
			out = append(out, j)
		}
	}
	if liveOK {
		for i := range out {
			if !out[i].live && (out[i].state == "RUNNING" || out[i].state == "PENDING") {
				out[i].state = "ENDED"
			}
		}
	}
	sortJobs(out)
	return out
}

// dayName names day for the title: "today", "yesterday", "Mon 30.11.".
func dayName(day int) string {
	switch day {
	case 0:
		return "today"
	case -1:
		return "yesterday"
	}
	return time.Now().AddDate(0, 0, day).Format("Mon 02.01.")
}

// compareJobIDs orders "99" before "100" and "123_2" before "123_10".
func compareJobIDs(a, b string) int {
	num := func(s string) (int, string) {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		n, _ := strconv.Atoi(s[:i])
		return n, s[i:]
	}
	for a != "" && b != "" {
		na, ra := num(a)
		nb, rb := num(b)
		if na != nb {
			return na - nb
		}
		if ra == "" || rb == "" || ra[0] != rb[0] {
			return strings.Compare(ra, rb)
		}
		a, b = ra[1:], rb[1:]
	}
	return strings.Compare(a, b)
}

func (m *Model) onJobsList(msg jobsListMsg) tea.Cmd {
	v := m.jobs
	if v == nil || msg.v != v {
		return nil
	}
	v.loading = false
	if msg.day == 0 {
		v.err = msg.err
		if msg.err == nil {
			// a job left squeue: sacct knows how it ended
			for _, old := range v.squeue {
				if !slices.ContainsFunc(msg.jobs, func(j slurmJob) bool { return j.id == old.id }) {
					v.acctAt = time.Time{}
				}
			}
			v.squeue, v.liveOK = msg.jobs, true
		}
		if msg.acctAsked {
			v.acctAt, v.acctErr = time.Now(), msg.acctErr
			if msg.acctErr == nil {
				v.acct = msg.acct
			}
		}
	} else if msg.acctErr != nil {
		v.pastErr[msg.day] = msg.acctErr
	} else {
		v.past[msg.day] = msg.acct
		delete(v.pastErr, msg.day)
	}
	if msg.day == v.day && (msg.day < 0 || msg.err == nil) {
		v.show()
	}
	if v.ticking {
		return nil
	}
	v.ticking = true
	return m.jobsTick(v)
}

// ready tells whether the day shown has an answer, a list or an error.
func (v *jobsView) ready() bool {
	if v.day == 0 {
		return !v.updated.IsZero() || v.err != nil
	}
	_, ok := v.past[v.day]
	return ok || v.pastErr[v.day] != nil
}

// dayErr is the error of the last listing of the day shown.
func (v *jobsView) dayErr() error {
	if v.day < 0 {
		return v.pastErr[v.day]
	}
	if v.err != nil {
		return v.err
	}
	return v.acctErr
}

// show puts the jobs of the day shown into the list. The cursor stays on
// its job, goes to the job of focus, or to the newest job when the list
// or the day is new.
func (v *jobsView) show() {
	at := v.focus
	if at == "" && v.shown == v.day && v.cursor < len(v.jobs) {
		at = v.jobs[v.cursor].id
	}
	newDay := v.shown != v.day || !v.placed
	if v.day == 0 {
		v.jobs = mergeJobs(v.acct, v.squeue, v.liveOK)
	} else {
		v.jobs = v.past[v.day]
	}
	v.shown, v.placed, v.focus, v.updated = v.day, true, "", time.Now()
	for id := range v.marked {
		if !slices.ContainsFunc(v.jobs, func(j slurmJob) bool { return j.id == id }) {
			delete(v.marked, id)
		}
	}
	if i := slices.IndexFunc(v.jobs, func(j slurmJob) bool { return j.id == at }); i >= 0 {
		v.cursor = i
	} else if newDay {
		v.cursor = len(v.jobs) - 1
	}
	v.cursor = min(max(v.cursor, 0), max(len(v.jobs)-1, 0))
}

// goDay shows the day d days from the one shown, never after today.
func (m *Model) goDay(d int) tea.Cmd {
	v := m.jobs
	day := min(v.day+d, 0)
	if day == v.day {
		return nil
	}
	v.day, v.marked, v.offset = day, map[string]bool{}, 0
	if v.ready() {
		if day < 0 || v.liveOK {
			v.show()
		}
		return nil
	}
	v.loading = true
	return m.listJobs()
}

func (m *Model) onJobsTick(msg jobsTickMsg) tea.Cmd {
	v := m.jobs
	if v == nil || msg.v != v {
		return nil
	}
	v.ticking = false
	if v.loading || v.day < 0 { // the listing on its way starts the next tick, a past day does not change
		v.ticking = true
		return m.jobsTick(v)
	}
	v.loading = true
	return m.listJobs()
}

// chosen returns the marked jobs, or the one under the cursor.
func (v *jobsView) chosen() []slurmJob {
	var out []slurmJob
	for _, j := range v.jobs {
		if v.marked[j.id] {
			out = append(out, j)
		}
	}
	if len(out) == 0 && v.cursor < len(v.jobs) {
		out = append(out, v.jobs[v.cursor])
	}
	return out
}

func (m *Model) jobsKey(k tea.KeyMsg) tea.Cmd {
	v := m.jobs
	rows := m.jobRows()
	var cur *slurmJob
	if v.cursor < len(v.jobs) && v.shown == v.day { // not the jobs of another day while this one loads
		cur = &v.jobs[v.cursor]
	}
	switch k.String() {
	case "esc", "ctrl+b":
		m.closeJobs()
		return nil
	case "up", "k":
		v.cursor--
	case "down", "j":
		v.cursor++
	case "pgup":
		v.cursor -= rows
	case "pgdown":
		v.cursor += rows
	case "home":
		v.cursor = 0
	case "end":
		v.cursor = len(v.jobs) - 1
	case " ", "insert":
		if cur != nil {
			if v.marked[cur.id] {
				delete(v.marked, cur.id)
			} else {
				v.marked[cur.id] = true
			}
			v.cursor++
		}
	case "a":
		if len(v.marked) > 0 {
			v.marked = map[string]bool{}
		} else {
			for _, j := range v.jobs {
				v.marked[j.id] = true
			}
		}
	case "enter":
		if cur == nil {
			return nil
		}
		if cur.dir == "" || cur.dir == "(null)" {
			m.setErr(fmt.Errorf("job %s: SLURM gives no directory", cur.id))
			return nil
		}
		i := v.pane
		m.closeJobs()
		m.active = i
		return m.load(i, cur.dir, "")
	case "o", "O":
		if cur != nil {
			return m.jobFile(*cur, k.String() == "O", false)
		}
	case "g":
		if cur != nil {
			return m.jobFile(*cur, false, true)
		}
	case "left":
		return m.goDay(-1)
	case "right":
		return m.goDay(1)
	case "x", "delete":
		if v.shown != v.day {
			return nil
		}
		js := slices.DeleteFunc(v.chosen(), func(j slurmJob) bool { return !j.live })
		if len(js) == 0 && len(v.jobs) > 0 {
			m.setErr(errors.New("only jobs that run or wait can be cancelled"))
			return nil
		}
		if len(js) > 0 {
			names := make([]string, len(js))
			for i, j := range js {
				names[i] = j.id + " " + j.name
			}
			m.openConfirm(fmt.Sprintf("Cancel %d job(s) with scancel: %s?", len(js), preview(names, 4)), func(m *Model) tea.Cmd {
				return m.cancelJobs(js)
			})
		}
		return nil
	case "n":
		return m.askSbatch()
	case "ctrl+r":
		if !v.loading {
			v.loading = true
			if v.day == 0 {
				v.acctAt = time.Time{}
			}
			return m.listJobs()
		}
	}
	v.cursor = min(max(v.cursor, 0), max(len(v.jobs)-1, 0))
	return nil
}

func (m *Model) cancelJobs(js []slurmJob) tea.Cmd {
	r := m.runners[m.jobs.pane]
	ids := make([]string, len(js))
	for i, j := range js {
		ids[i] = shell.Quote(j.id)
		delete(m.jobs.marked, j.id)
	}
	return func() tea.Msg {
		_, err := runText(r, "/", "scancel "+strings.Join(ids, " "))
		if err != nil {
			return jobsDoneMsg{err: fmt.Errorf("scancel: %w", err)}
		}
		return jobsDoneMsg{text: fmt.Sprintf("%d job(s) cancelled", len(js))}
	}
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9._/+=:,-]+$`)

// shellWord quotes s only when a shell would change it.
func shellWord(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return shell.Quote(s)
}

// askSbatch asks for the arguments of sbatch, the file under the cursor in
// the server pane is filled in.
func (m *Model) askSbatch() tea.Cmd {
	i := m.jobs.pane
	p := m.panes[i]
	value := ""
	if e, ok := p.current(); ok && !e.IsDir {
		value = shellWord(e.Name)
	}
	return m.openInput("sbatch in "+m.location(i)+" (script and options, e.g. --array=1-10 run.sh)", value,
		func(m *Model, args string) tea.Cmd {
			args = strings.TrimSpace(args)
			if args == "" {
				return nil
			}
			r, dir := m.runners[i], p.cwd
			return func() tea.Msg {
				out, err := runText(r, dir, "sbatch "+args)
				if err != nil {
					return jobsDoneMsg{err: fmt.Errorf("sbatch: %w", err)}
				}
				line := lastLine(out) // "Submitted batch job 12345"
				id := line[strings.LastIndexByte(line, ' ')+1:]
				return jobsDoneMsg{text: line, focus: id}
			}
		})
}

func (m *Model) onJobsDone(msg jobsDoneMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(msg.err)
	} else {
		m.setStatus(msg.text)
	}
	v := m.jobs
	if v == nil {
		return nil
	}
	if msg.focus != "" { // sbatch: the new job is today
		v.focus = msg.focus
		v.day = 0
	}
	if v.loading {
		return nil
	}
	v.loading = true
	return m.listJobs()
}

var (
	stdoutField = regexp.MustCompile(`(?:^|\s)StdOut=(\S*)`)
	stderrField = regexp.MustCompile(`(?:^|\s)StdErr=(\S*)`)
	jobField    = regexp.MustCompile(`(?:^|\s)(JobId|JobName|UserId|ArrayJobId|ArrayTaskId|BatchHost|WorkDir)=(\S*)`)
)

// jobFile finds the output file (or with stderr the error file) of j with
// scontrol and opens it as a tab that follows the file. With jump the server
// pane goes to the directory of the file instead, the cursor on the file.
func (m *Model) jobFile(j slurmJob, stderr, jump bool) tea.Cmd {
	i := m.jobs.pane
	f, r := m.panes[i].fs, m.runners[i]
	return func() tea.Msg {
		out, err := runText(r, "/", "scontrol show job -o "+shell.Quote(j.id))
		line, _, _ := strings.Cut(out, "\n") // an array job that waits lists every task
		guessed := false
		if err != nil || !strings.Contains(line, "JobId=") {
			if j.live {
				return jobFileMsg{err: fmt.Errorf("scontrol: %w", err)}
			}
			// SLURM forgets a job a few minutes after its end
			line, guessed = endedJobLine(r, j)
		}
		re := stdoutField
		if stderr {
			re = stderrField
		}
		p := jobPath(line, re, f)
		if p == "" {
			return jobFileMsg{err: fmt.Errorf("job %s: SLURM names no file", j.id)}
		}
		st, err := f.Stat(p)
		if err != nil && guessed {
			return jobFileMsg{err: fmt.Errorf("%s is not there: SLURM no longer knows the log files of job %s, ferry looked for the default name", p, j.id)}
		}
		if err == nil && !j.live && !j.end.IsZero() && st.ModTime.After(j.end.Add(2*time.Minute)) {
			warn := fmt.Sprintf("⚠ %s was changed after job %s ended (%s, the job ended %s): it may hold the output of a later run",
				f.Base(p), j.id, st.ModTime.Format("02.01. 15:04"), j.end.Format("02.01. 15:04"))
			return jobFileMsg{pane: i, path: p, jump: jump, warn: warn}
		}
		if err != nil {
			if jump { // a waiting job: its directory may be there already
				if st, derr := f.Stat(f.Dir(p)); derr == nil && st.IsDir {
					return jobFileMsg{pane: i, path: p, jump: true, missing: true}
				}
			}
			if j.state == "PENDING" {
				return jobFileMsg{err: fmt.Errorf("%s does not exist yet, the job is waiting", p)}
			}
			return jobFileMsg{err: fmt.Errorf("%s: %w", p, err)}
		}
		return jobFileMsg{pane: i, path: p, jump: jump}
	}
}

// endedJobLine makes a line like that of scontrol for a job SLURM no longer
// knows: the log files from sacct (StdOut and StdErr, only newer versions
// have them), otherwise the default name slurm-<id>.out in the directory
// of the job. guessed: the default name.
func endedJobLine(r shell.Runner, j slurmJob) (line string, guessed bool) {
	base, task, _ := strings.Cut(j.id, "_")
	line = fmt.Sprintf("JobId=%s JobName=%s WorkDir=%s", base, j.name, j.dir)
	if task != "" {
		line += fmt.Sprintf(" ArrayJobId=%s ArrayTaskId=%s", base, task)
	}
	out, err := runText(r, "/", "sacct -X -n -P -j "+shell.Quote(j.id)+" -o StdOut,StdErr")
	first, _, _ := strings.Cut(out, "\n")
	if o, e, ok := strings.Cut(strings.TrimSpace(first), "|"); err == nil && ok && o != "" {
		return line + " StdOut=" + o + " StdErr=" + e, false
	}
	def := "slurm-" + j.id + ".out"
	return line + " StdOut=" + def + " StdErr=" + def, true
}

// jobPath takes the file from the scontrol line and fills in the patterns
// of sbatch --output that older SLURM versions leave in it.
func jobPath(line string, re *regexp.Regexp, f fsys.FS) string {
	fields := map[string]string{}
	for _, m := range jobField.FindAllStringSubmatch(line, -1) {
		fields[m[1]] = m[2]
	}
	p := ""
	if m := re.FindStringSubmatch(line); m != nil {
		p = m[1]
	}
	if p == "" || p == "(null)" {
		return ""
	}
	p = expandSlurmPattern(p, fields)
	if !strings.HasPrefix(p, "/") && fields["WorkDir"] != "" {
		p = f.Join(fields["WorkDir"], p)
	}
	return p
}

// expandSlurmPattern replaces %j, %x and the other patterns of
// sbatch --output, "%4j" pads the number with zeros.
func expandSlurmPattern(p string, f map[string]string) string {
	if !strings.Contains(p, "%") {
		return p
	}
	user, _, _ := strings.Cut(f["UserId"], "(")
	array := f["ArrayJobId"]
	if array == "" {
		array = f["JobId"]
	}
	task := f["ArrayTaskId"]
	if task == "" {
		task = "4294967294" // what SLURM writes for a job without array
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '%' || i+1 == len(p) {
			b.WriteByte(p[i])
			continue
		}
		j := i + 1
		for j < len(p) && p[j] >= '0' && p[j] <= '9' {
			j++
		}
		if j == len(p) {
			b.WriteString(p[i:])
			break
		}
		width, _ := strconv.Atoi(p[i+1 : j])
		var val string
		switch p[j] {
		case '%':
			val = "%"
		case 'j', 'J':
			val = f["JobId"]
		case 'A':
			val = array
		case 'a':
			val = task
		case 'x':
			val = f["JobName"]
		case 'u':
			val = user
		case 'N':
			val = f["BatchHost"]
		case 'n', 't':
			val = "0"
		default:
			b.WriteString(p[i : j+1])
			i = j
			continue
		}
		if _, err := strconv.Atoi(val); err == nil && len(val) < width {
			val = strings.Repeat("0", width-len(val)) + val
		}
		b.WriteString(val)
		i = j
	}
	return b.String()
}

func (m *Model) onJobFile(msg jobFileMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(msg.err)
		return nil
	}
	f := m.panes[msg.pane].fs
	if msg.jump {
		if m.mode == modeJobs {
			m.closeJobs()
		}
		m.active = msg.pane
		cmd := m.load(msg.pane, f.Dir(msg.path), f.Base(msg.path))
		switch {
		case msg.missing:
			m.setStatus(f.Base(msg.path) + " does not exist yet, the job has not written it")
		case msg.warn != "":
			m.setErr(errors.New(msg.warn))
		}
		return cmd
	}
	if m.mode != modeJobs { // the list was closed meanwhile
		m.setStatus("output of the job: " + msg.path)
		return nil
	}
	cmd := m.openTab(f, msg.path, f.Base(msg.path), 0)
	m.viewerReturn = modeJobs // Esc in the tab comes back to the list
	if msg.warn != "" {
		m.setErr(errors.New(msg.warn))
	}
	return cmd
}

func (m *Model) jobRows() int { return max(m.searchRows()-1, 3) }

func jobStyleFor(state string) func(strs ...string) string {
	switch state {
	case "RUNNING":
		return okStyle.Render
	case "PENDING", "COMPLETING", "CONFIGURING", "REQUEUED", "RESIZING", "ENDED":
		return plainStyle.Render
	case "COMPLETED":
		return dimStyle.Render
	}
	return errStyle.Render // FAILED, TIMEOUT, OUT_OF_MEMORY, CANCELLED, NODE_FAIL …
}

func (m *Model) jobsViewDraw(inner int) string {
	v := m.jobs
	var b strings.Builder
	title := "SLURM jobs on " + m.panes[v.pane].fs.Label() + " · " + dayName(v.day)
	if v.day < 0 {
		title += "   " + dimStyle.Render("→ newer day")
	}
	b.WriteString(titleStyle.Render(title))
	keys := []string{"Enter", "job dir", "o", "output", "←→", "day", "x", "scancel", "n", "sbatch", "Esc", "close",
		"g", "log dir", "Space", "mark", "O", "errors", "Ctrl+r", "reload"}
	err := v.dayErr()
	switch {
	case v.day == 0 && v.err != nil && (len(v.jobs) == 0 || v.shown != 0):
		b.WriteString("\n" + errStyle.Render(ansi.Truncate(v.err.Error(), inner, "…")))
		b.WriteString("\n" + hints(inner, "←→", "day", "Ctrl+r", "again", "Esc", "close"))
		return b.String()
	case !v.ready() || v.shown != v.day && (v.day < 0 || !v.liveOK):
		if err != nil && v.day < 0 {
			b.WriteString("\n" + errStyle.Render(ansi.Truncate(err.Error(), inner, "…")))
			b.WriteString("\n" + hints(inner, "←→", "day", "Ctrl+r", "again", "Esc", "close"))
			return b.String()
		}
		b.WriteString("\n" + dimStyle.Render("asking SLURM …"))
		b.WriteString("\n" + hints(inner, "←→", "day", "Esc", "close"))
		return b.String()
	case len(v.jobs) == 0:
		text := "no jobs " + dayName(v.day)
		if v.day < -1 {
			text = "no jobs on " + dayName(v.day)
		}
		if err != nil {
			text += ", " + err.Error()
		}
		b.WriteString("\n" + dimStyle.Render(ansi.Truncate(text+", updated "+v.updated.Format("15:04:05"), inner, "…")))
		b.WriteString("\n" + hints(inner, "←→", "day", "n", "sbatch", "Ctrl+r", "reload", "Esc", "close"))
		return b.String()
	}
	rows := m.jobRows()
	if v.cursor < v.offset {
		v.offset = v.cursor
	}
	if v.cursor >= v.offset+rows {
		v.offset = v.cursor - rows + 1
	}
	idW, partW := len("JOBID"), len("PARTITION")
	for _, j := range v.jobs {
		idW = max(idW, ansi.StringWidth(j.id))
		partW = max(partW, ansi.StringWidth(j.partition))
	}
	idW, partW = min(idW, 20), min(partW, 14)
	const stateW, timeW, nodesW = 13, 11, 5
	rest := max(inner-2-idW-1-stateW-1-timeW-1-timeW-1-nodesW-1-partW-1, 20)
	nameW := rest / 2
	whereW := rest - nameW - 1
	line := func(mark, id, state, elapsed, limit, nodes, part, name, where string) string {
		return mark + padRight(ansi.Truncate(id, idW, "…"), idW) + " " + padRight(ansi.Truncate(state, stateW, "…"), stateW) + " " +
			padLeft(elapsed, timeW) + " " + padLeft(limit, timeW) + " " + padLeft(nodes, nodesW) + " " +
			padRight(ansi.Truncate(part, partW, "…"), partW) + " " + padRight(ansi.Truncate(name, nameW, "…"), nameW) + " " +
			ansi.Truncate(where, whereW, "…")
	}
	b.WriteString("\n" + dimStyle.Render(padRight(line("  ", "JOBID", "STATE", "TIME", "LIMIT", "NODES", "PARTITION", "NAME", "NODES / REASON / EXIT"), inner)))
	for r := 0; r < rows; r++ {
		idx := v.offset + r
		if idx >= len(v.jobs) {
			b.WriteString("\n")
			continue
		}
		j := v.jobs[idx]
		mark := "  "
		if v.marked[j.id] {
			mark = "● "
		}
		row := padRight(line(mark, j.id, j.state, j.elapsed, j.limit, j.nodes, j.partition, j.name, j.where), inner)
		st := jobStyleFor(j.state)
		switch {
		case v.marked[j.id] && idx == v.cursor:
			st = selStyle.Background(cursorBgActive).Render
		case v.marked[j.id]:
			st = selStyle.Render
		case idx == v.cursor:
			st = plainStyle.Background(cursorBgActive).Render
		}
		b.WriteString("\n" + st(row))
	}
	dir := ""
	if v.cursor < len(v.jobs) {
		dir = v.jobs[v.cursor].dir
	}
	b.WriteString("\n" + dimStyle.Render(truncLeft("dir "+dir, inner)))
	running, pending, failed := 0, 0, 0
	for _, j := range v.jobs {
		switch j.state {
		case "RUNNING":
			running++
		case "PENDING":
			pending++
		case "COMPLETED", "ENDED", "COMPLETING", "CONFIGURING", "REQUEUED", "RESIZING":
		default:
			failed++
		}
	}
	count := fmt.Sprintf("%d jobs: %d running, %d waiting", len(v.jobs), running, pending)
	if failed > 0 {
		count += fmt.Sprintf(", %d failed", failed)
	}
	count += ", as of " + v.updated.Format("15:04:05")
	if n := len(v.marked); n > 0 {
		count += fmt.Sprintf(", %d marked", n)
	}
	if err != nil { // the last listing failed, the jobs shown are older
		count = errStyle.Render(err.Error()) + "  " + dimStyle.Render(count)
	} else {
		count = dimStyle.Render(count)
	}
	b.WriteString("\n" + count + "  " + hints(inner-ansi.StringWidth(count)-2, keys...))
	return b.String()
}
