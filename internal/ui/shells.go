package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Shells keep running in the background, on the server and locally. S opens
// a new one in the current directory. Inside a shell Ctrl+s goes back to
// ferry, Ctrl+→ and Ctrl+← (or Ctrl+PgDn, Ctrl+PgUp) switch to the next and previous shell and
// Ctrl+t opens a new one in the directory of the shell (the keys are in
// [shell_keys]). Each switch shows the tabs in the first line and the last
// output of that shell below. In ferry Ctrl+s returns to the last shell and
// t shows the shells as tabs. When a server shell's directory changed, the
// server pane follows it on the way back. Server shells run in tmux if the
// server has it: Ctrl+k keeps one after ferry ends, the next ferry brings it
// back, and after a break of the connection ferry attaches to them again.

// starter is a runner that can keep shells in the background.
type starter interface {
	Start(id int, dir string, w, h int) (*shell.Session, error)
}

var _ starter = (*shell.Remote)(nil)

// keeper is a runner whose shells run in tmux (on the server, if it has
// tmux): Ctrl+k keeps a shell after ferry ends, a break of the connection
// does not end the shells, ferry attaches to them again. See shell/tmux.go.
type keeper interface {
	Keep(s *shell.Session, keep bool, idle time.Duration) error
	Reattach(id int, name, dir string, w, h int) (*shell.Session, error)
	KeptShells(idle time.Duration) ([]shell.KeptShell, error)
	EndTmux(names []string) error
	TmuxBar(s *shell.Session, bar string) error
}

var _ keeper = (*shell.Remote)(nil)

// execAttach hands the terminal to the shells, waitShell reports output
// and the end of a shell. They and attachShellNow are fields of Model so
// tests can replace them.
func execAttach(a *attachExec, done func(error) tea.Msg) tea.Cmd { return tea.Exec(a, done) }

func waitShell(s *bgShell) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-s.Notify():
			return shellOutputMsg{id: s.ID}
		case <-s.Done():
			return shellEndedMsg{id: s.ID}
		}
	}
}

func attachShellNow(s *bgShell, keys shell.Keys, bar, title string) (shell.Action, error) {
	return s.Attach(keys, bar, title)
}

type bgShell struct {
	*shell.Session
	side int
	cwd  string // directory at the last detach, the pane follows changes
	// lost: the connection broke, the tmux session is still on the server
	// and comes back after the reconnect (reattaching: on its way).
	lost, reattaching bool
	tmuxBar           string // the bar its tmux session shows now
}

type (
	shellStartedMsg struct {
		s    *shell.Session
		side int
		err  error
	}
	shellDetachedMsg struct {
		id      int // the shell shown last
		action  shell.Action
		started []*bgShell // opened inside the shells, they need waitShell
		err     error
	}
	shellEndedMsg struct{ id int }
	keptShellsMsg struct {
		list []shell.KeptShell
		err  error
	}
	// shellBackMsg brings a tmux session back: a kept shell at the start, or
	// a lost one after the reconnect (again).
	shellBackMsg struct {
		id    int
		s     *shell.Session
		side  int
		dir   string
		again bool
		err   error
	}
	shellOutputMsg struct{ id int } // new output in the background: redraw
	shellCwdMsg    struct {
		id  int
		dir string
	}
)

// attachExec runs the shells through tea.Exec, which hands the terminal
// over. Switching between shells happens inside Run, without the panes in
// between. Run runs on the goroutine of the event loop, which waits for it,
// so it may use the model.
type attachExec struct {
	m       *Model
	s       *bgShell
	action  shell.Action
	started []*bgShell
	err     error // a new shell that did not start
}

func (*attachExec) SetStdin(io.Reader)  {}
func (*attachExec) SetStdout(io.Writer) {}
func (*attachExec) SetStderr(io.Writer) {}

func (a *attachExec) Run() error {
	m := a.m
	// tea.Exec has left the screen of ferry: until the shell draws, the
	// terminal would show what it showed before ferry started.
	fmt.Fprint(m.termOut, "\x1b[H\x1b[2J")
	for {
		m.lastShell = a.s.ID
		tabs := m.barTabs(a.s)
		m.showTmuxBar(a.s, tabs)
		act, err := m.attachShellNow(a.s, m.shellKeys, m.ansiBar(tabs), m.shellTitle(a.s))
		a.action = act
		switch {
		case err != nil || act == shell.Exited || act == shell.Back:
			return err
		case act == shell.New:
			ns, err := m.startShellNow(a.s)
			if err != nil {
				a.err, a.action = fmt.Errorf("new shell: %w", err), shell.Back
				return nil
			}
			a.started = append(a.started, ns)
			a.s = ns
		case act == shell.Keep:
			if err := m.toggleKeep(a.s); err != nil {
				a.err, a.action = err, shell.Back
				return nil
			}
		case act == shell.Next:
			a.s = m.neighborShell(a.s, 1)
		case act == shell.Prev:
			a.s = m.neighborShell(a.s, -1)
		}
	}
}

func (m *Model) shellByID(id int) *bgShell {
	for _, s := range m.shells {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// neighborShell is the running shell d places after s, wrapping around.
func (m *Model) neighborShell(s *bgShell, d int) *bgShell {
	var live []*bgShell
	for _, x := range m.shells {
		if x == s || !x.Exited() {
			live = append(live, x)
		}
	}
	for i, x := range live {
		if x == s {
			return live[((i+d)%len(live)+len(live))%len(live)]
		}
	}
	return s
}

// newShell starts a background shell in the current directory of side i.
func (m *Model) newShell(i int) tea.Cmd {
	st, ok := m.runners[i].(starter)
	if !ok {
		return m.openShellOnce(i)
	}
	m.shellSeq++
	id, dir, w, h := m.shellSeq, m.panes[i].cwd, m.width, m.height
	m.setStatus("starting shell …")
	return func() tea.Msg {
		s, err := st.Start(id, dir, w, h)
		return shellStartedMsg{s: s, side: i, err: err}
	}
}

// startShellNow starts a shell next to cur, on its side and in its current
// directory. It runs inside attachExec.
func (m *Model) startShellNow(cur *bgShell) (*bgShell, error) {
	st, ok := m.runners[cur.side].(starter)
	if !ok {
		return nil, errors.New("this side has no background shells")
	}
	dir := cur.cwd
	if d := m.shellDir(cur); d != "" {
		dir = d
	}
	m.shellSeq++
	ss, err := st.Start(m.shellSeq, dir, m.width, m.height)
	if err != nil {
		return nil, err
	}
	s := &bgShell{Session: ss, side: cur.side, cwd: dir}
	m.shells = append(m.shells, s)
	return s, nil
}

// shellDir asks the server for the current directory of a shell there, ""
// if it is not known.
func (m *Model) shellDir(s *bgShell) string {
	if s.PID() == 0 || m.runners[s.side] == nil || !m.panes[s.side].fs.IsRemote() {
		return ""
	}
	out, ok := m.query(s.side, "readlink /proc/"+strconv.Itoa(s.PID())+"/cwd")
	if !ok {
		return ""
	}
	return strings.TrimSpace(out)
}

// quickRunner runs short queries without the login shell, which can take
// a second on a cluster.
type quickRunner interface {
	Quick(command string) (string, error)
}

// query runs a short command on side and returns its output.
func (m *Model) query(side int, command string) (string, bool) {
	r := m.runners[side]
	if q, ok := r.(quickRunner); ok {
		out, err := q.Quick(command)
		return out, err == nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	code, err := r.Run(ctx, "/", command, &out)
	return out.String(), err == nil && code == 0
}

func (m *Model) onShellStarted(msg shellStartedMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(fmt.Errorf("shell: %w", msg.err))
		return nil
	}
	s := &bgShell{Session: msg.s, side: msg.side, cwd: msg.s.Dir}
	m.shells = append(m.shells, s)
	return tea.Batch(m.attachShell(s), m.waitShell(s))
}

func (m *Model) attachShell(s *bgShell) tea.Cmd {
	if s.lost {
		m.setErr(fmt.Errorf("shell %d comes back after the reconnect", s.ID))
		return nil
	}
	m.lastShell = s.ID
	a := &attachExec{m: m, s: s}
	return m.execAttach(a, func(err error) tea.Msg {
		if a.err != nil {
			err = errors.Join(err, a.err)
		}
		return shellDetachedMsg{id: a.s.ID, action: a.action, started: a.started, err: err}
	})
}

// toShell is Ctrl+s in the panes: back to the last shell, or a new one.
func (m *Model) toShell() tea.Cmd {
	if s := m.shellByID(m.lastShell); s != nil {
		return m.attachShell(s)
	}
	if len(m.shells) > 0 {
		return m.attachShell(m.shells[len(m.shells)-1])
	}
	return m.newShell(m.active)
}

func (m *Model) onShellDetached(msg shellDetachedMsg) tea.Cmd {
	cmds := []tea.Cmd{m.reload(0), m.reload(1), tea.SetWindowTitle("ferry " + m.host)}
	for _, s := range msg.started {
		cmds = append(cmds, m.waitShell(s))
	}
	s := m.shellByID(msg.id)
	switch {
	case msg.err != nil && s != nil && s.Tmux() != "" && s.Lost():
		// the connection broke, onShellEnded says so
	case msg.err != nil:
		m.setErr(fmt.Errorf("shell %d: %w", msg.id, msg.err))
	case msg.action == shell.Exited:
		m.dropShell(msg.id)
		m.setStatus(fmt.Sprintf("shell %d ended", msg.id))
		return tea.Batch(cmds...)
	default:
		m.setStatus(fmt.Sprintf("shell %d keeps running · %s goes back, t shows the shells", msg.id, m.keys.helpKeys("Ctrl+s")))
	}
	if s == nil || s.PID() == 0 || m.runners[s.side] == nil || !m.panes[s.side].fs.IsRemote() {
		return tea.Batch(cmds...)
	}
	id := msg.id
	return tea.Batch(append(cmds, func() tea.Msg { return shellCwdMsg{id: id, dir: m.shellDir(s)} })...)
}

// onShellCwd moves the pane to the shell's directory if the shell changed
// it since the last time.
func (m *Model) onShellCwd(msg shellCwdMsg) tea.Cmd {
	s := m.shellByID(msg.id)
	if s == nil || msg.dir == "" || msg.dir == s.cwd {
		return nil
	}
	s.cwd = msg.dir
	m.active = s.side
	if m.panes[s.side].cwd == msg.dir {
		return nil
	}
	return m.load(s.side, msg.dir, "")
}

func (m *Model) dropShell(id int) {
	for i, s := range m.shells {
		if s.ID == id {
			m.shells = append(m.shells[:i], m.shells[i+1:]...)
			if m.shellCursor > len(m.shells) {
				m.shellCursor = len(m.shells)
			}
			return
		}
	}
}

// closeShells ends the shells when ferry ends, also their tmux sessions,
// except the kept ones.
func (m *Model) closeShells() {
	for side := range m.runners {
		k, ok := m.runners[side].(keeper)
		if !ok {
			continue
		}
		var end []string
		for _, s := range m.shells {
			if s.side == side && s.Tmux() != "" && !s.Kept() {
				end = append(end, s.Tmux())
			}
		}
		_ = k.EndTmux(end)
	}
	for _, s := range m.shells {
		_ = s.Close()
	}
	m.shells = nil
}

// endShell closes a shell for good, with its tmux session, kept or not.
func (m *Model) endShell(s *bgShell) {
	if k, ok := m.runners[s.side].(keeper); ok && s.Tmux() != "" {
		_ = k.EndTmux([]string{s.Tmux()})
	}
	_ = s.Close()
	m.dropShell(s.ID)
}

// toggleKeep is Ctrl+k: the shell keeps running after ferry ends, or ends
// with ferry again.
func (m *Model) toggleKeep(s *bgShell) error {
	k, ok := m.runners[s.side].(keeper)
	if !ok || !m.panes[s.side].fs.IsRemote() {
		return fmt.Errorf("shell %d cannot be kept, only server shells can outlive ferry", s.ID)
	}
	if s.Tmux() == "" {
		return fmt.Errorf("shell %d cannot be kept: it does not run in tmux, is tmux installed on %s?", s.ID, m.host)
	}
	keep := !s.Kept()
	if err := k.Keep(s.Session, keep, m.keptIdle()); err != nil {
		return fmt.Errorf("keeping shell %d: %w", s.ID, err)
	}
	key := shell.FirstKeyHelp(m.cfg.ShellKeys, shell.Keep)
	if keep {
		idle := ""
		if n := m.cfg.KeptShellIdleMinutes; n > 0 {
			idle = fmt.Sprintf(", it ends after %d min at the prompt without ferry", n)
		}
		m.setStatus(fmt.Sprintf("shell %d is kept: it keeps running when ferry closes%s · %s undoes it", s.ID, idle, key))
	} else {
		m.setStatus(fmt.Sprintf("shell %d is not kept any more, it ends with ferry", s.ID))
	}
	return nil
}

// onShellEnded drops a shell that ended. A tmux shell that only lost the
// connection stays and comes back after the reconnect.
func (m *Model) onShellEnded(id int) tea.Cmd {
	s := m.shellByID(id)
	if s == nil {
		return nil
	}
	if s.Tmux() != "" && s.Lost() {
		s.lost = true
		m.setErr(fmt.Errorf("shell %d lost the connection, it comes back after the reconnect", id))
		if m.offline == nil { // the break may be over already
			return m.reattach(s)
		}
		return nil
	}
	m.dropShell(id)
	if m.offline != nil {
		m.setErr(fmt.Errorf("shell %d ended with the connection, Ctrl+t opens a new one after the reconnect", id))
	} else {
		m.setStatus(fmt.Sprintf("shell %d ended", id))
	}
	return nil
}

// findKeptShells asks the server for the shells kept by an earlier ferry.
func (m *Model) findKeptShells() tea.Cmd {
	k, ok := m.runners[1].(keeper)
	if !ok || m.localOnly {
		return nil
	}
	idle := m.keptIdle()
	return func() tea.Msg {
		list, err := k.KeptShells(idle)
		return keptShellsMsg{list: list, err: err}
	}
}

// keptIdle is how long a kept shell may wait at its prompt without ferry
// before it ends, 0 = never.
func (m *Model) keptIdle() time.Duration {
	return time.Duration(max(m.cfg.KeptShellIdleMinutes, 0)) * time.Minute
}

func (m *Model) onKeptShells(msg keptShellsMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(fmt.Errorf("looking for kept shells: %w", msg.err))
		return nil
	}
	k, ok := m.runners[1].(keeper)
	if !ok || len(msg.list) == 0 {
		return nil
	}
	var cmds []tea.Cmd
	w, h := m.termSize()
	for _, ks := range msg.list {
		m.shellSeq++
		id, ks := m.shellSeq, ks
		cmds = append(cmds, func() tea.Msg {
			s, err := k.Reattach(id, ks.Name, ks.Dir, w, h)
			return shellBackMsg{id: id, s: s, side: 1, dir: ks.Dir, err: err}
		})
	}
	n := "1 kept shell is"
	if len(msg.list) > 1 {
		n = fmt.Sprintf("%d kept shells are", len(msg.list))
	}
	m.setStatus(n + " back · Ctrl+s or t shows them")
	return tea.Batch(cmds...)
}

func (m *Model) termSize() (int, int) {
	w, h := m.width, m.height
	if w <= 0 || h <= 0 {
		w, h = 80, 24
	}
	return w, h
}

// reattach connects a lost tmux shell again.
func (m *Model) reattach(s *bgShell) tea.Cmd {
	k, ok := m.runners[s.side].(keeper)
	if !ok || s.reattaching {
		return nil
	}
	s.reattaching = true
	id, side, name, dir := s.ID, s.side, s.Tmux(), s.cwd
	w, h := m.termSize()
	return func() tea.Msg {
		ss, err := k.Reattach(id, name, dir, w, h)
		return shellBackMsg{id: id, s: ss, side: side, dir: dir, again: true, err: err}
	}
}

// reattachLost brings back the shells that lost the connection.
func (m *Model) reattachLost() tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range m.shells {
		if s.lost {
			cmds = append(cmds, m.reattach(s))
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) onShellBack(msg shellBackMsg) tea.Cmd {
	if !msg.again {
		if msg.err != nil {
			m.setErr(fmt.Errorf("kept shell: %w", msg.err))
			return nil
		}
		s := &bgShell{Session: msg.s, side: msg.side, cwd: msg.dir}
		i := 0
		for i < len(m.shells) && m.shells[i].ID < s.ID {
			i++
		}
		m.shells = append(m.shells[:i], append([]*bgShell{s}, m.shells[i:]...)...)
		return m.waitShell(s)
	}
	s := m.shellByID(msg.id)
	if s == nil { // closed while it was away
		if msg.s != nil {
			_ = msg.s.Close()
		}
		return nil
	}
	s.reattaching = false
	if msg.err != nil {
		m.setErr(fmt.Errorf("shell %d is still away: %w", s.ID, msg.err))
		return nil
	}
	s.Session, s.lost = msg.s, false
	m.setStatus(fmt.Sprintf("shell %d is back", s.ID))
	return m.waitShell(s)
}

// shellPlace is where a shell is: "cluster:~/run".
func (m *Model) shellPlace(s *bgShell) string {
	return m.panes[s.side].fs.Label() + ":" + s.cwd
}

// shellCmds are the commands running in the server shells now, by PID, in
// one query per side. A shell idle at a prompt, a local shell and one whose
// PID has not arrived yet are missing.
func (m *Model) shellCmds() map[int]string {
	cmds := map[int]string{}
	for side := range m.runners {
		var pids []string
		for _, s := range m.shells {
			if s.side == side && s.PID() != 0 && !s.Exited() {
				pids = append(pids, strconv.Itoa(s.PID()))
			}
		}
		if len(pids) == 0 || m.runners[side] == nil || !m.panes[side].fs.IsRemote() {
			continue
		}
		out, ok := m.query(side, "for p in "+strings.Join(pids, " ")+
			`; do printf '%s ' "$p"; ps --ppid "$p" -o comm= 2>/dev/null | head -1; echo; done`)
		if !ok {
			continue
		}
		for _, l := range strings.Split(out, "\n") {
			p, c, _ := strings.Cut(strings.TrimSpace(l), " ")
			if pid, err := strconv.Atoi(p); err == nil && strings.TrimSpace(c) != "" {
				cmds[pid] = strings.TrimSpace(c)
			}
		}
	}
	return cmds
}

func (m *Model) shellAge(s *bgShell) string {
	age := int(time.Since(s.Started).Minutes())
	if age >= 60 {
		return fmt.Sprintf("%d h %d min", age/60, age%60)
	}
	return fmt.Sprintf("%d min", age)
}

// barTab is one shell on the bar inside the shells.
type barTab struct {
	label       string // " 1 snakemake "
	cur, unseen bool
}

// barTabs are the shells on the bar. A tab shows the command running in the
// shell, or its place (shellPlace) if it is idle or the command is not known.
func (m *Model) barTabs(cur *bgShell) []barTab {
	var tabs []barTab
	cmds := m.labels.get(m.shellCmds)
	for _, s := range m.shells {
		if s != cur && s.Exited() {
			continue
		}
		name, ok := cmds[s.PID()]
		if !ok || s.PID() == 0 {
			name = m.shellPlace(s)
		}
		label := fmt.Sprintf(" %d %s%s ", s.ID, truncLeft(name, 28), keptMark(s))
		tabs = append(tabs, barTab{label: label, cur: s == cur, unseen: s != cur && s.Unseen()})
	}
	return tabs
}

// keptMark follows the name of a kept shell on its tab.
func keptMark(s *bgShell) string {
	if s.Kept() {
		return " (kept)"
	}
	return ""
}

func (m *Model) barHelp() string {
	names := m.cfg.ShellKeys
	return fmt.Sprintf("  %s %s switch · %s new · %s keep · %s ferry",
		shell.FirstKeyHelp(names, shell.Prev), shell.FirstKeyHelp(names, shell.Next),
		shell.FirstKeyHelp(names, shell.New), shell.FirstKeyHelp(names, shell.Keep), shell.FirstKeyHelp(names, shell.Back))
}

// shellBar is the first line of the screen inside a shell: the shells as
// tabs, the shown one inverted, and the keys.
func (m *Model) shellBar(cur *bgShell) string { return m.ansiBar(m.barTabs(cur)) }

func (m *Model) ansiBar(tabs []barTab) string {
	var b strings.Builder
	b.WriteString("\x1b[0m")
	for _, t := range tabs {
		switch {
		case t.cur:
			b.WriteString("\x1b[7m" + t.label + "\x1b[27m")
		case t.unseen:
			b.WriteString(t.label + "●")
		default:
			b.WriteString(t.label)
		}
	}
	b.WriteString("\x1b[2m" + m.barHelp() + "\x1b[0m")
	return ansi.Truncate(b.String(), max(m.width-1, 20), "…")
}

// tmuxBar is shellBar for the status line of tmux, which draws the whole
// screen of a shell in tmux.
// It has no ● for unseen output: that changes often, and every change of
// the status line makes tmux draw all its clients again.
func (m *Model) tmuxBarOf(tabs []barTab) string {
	var b strings.Builder
	for _, t := range tabs {
		l := shell.TmuxEscape(t.label)
		if t.cur {
			l = "#[reverse]" + l + "#[noreverse]"
		}
		b.WriteString(l)
	}
	b.WriteString("#[dim]" + shell.TmuxEscape(m.barHelp()) + "#[nodim]")
	return b.String()
}

// showTmuxBar gives the tmux session of s the bar, if it changed since the
// last time. It runs in the background: the shell is shown at once, tmux
// draws the bar when it arrives. tmux then draws all its clients again,
// that output of the other shells is no news (Quiet).
func (m *Model) showTmuxBar(s *bgShell, tabs []barTab) {
	k, ok := m.runners[s.side].(keeper)
	if !ok || !m.panes[s.side].fs.IsRemote() {
		return
	}
	bar := m.tmuxBarOf(tabs)
	if bar == s.tmuxBar {
		return
	}
	s.tmuxBar = bar
	for _, o := range m.shells {
		if o != s && o.side == s.side {
			o.Quiet(3 * time.Second)
		}
	}
	go func(ss *shell.Session) { _ = k.TmuxBar(ss, bar) }(s.Session)
}

// labelCache holds the commands running in the shells (shellCmds) for a
// few seconds, so switching between shells does not wait for the server
// each time. An old entry is used once more while a new one is fetched.
type labelCache struct {
	mu       sync.Mutex
	cmds     map[int]string
	at       time.Time
	fetching bool
}

const labelMaxAge = 10 * time.Second

func (c *labelCache) get(fetch func() map[int]string) map[int]string {
	c.mu.Lock()
	fresh := c.cmds != nil && time.Since(c.at) < labelMaxAge
	cmds := c.cmds
	if c.cmds == nil || fresh || c.fetching {
		c.mu.Unlock()
		if cmds == nil {
			cmds = fetch()
			c.mu.Lock()
			c.cmds, c.at = cmds, time.Now()
			c.mu.Unlock()
		}
		return cmds
	}
	c.fetching = true
	c.mu.Unlock()
	go func() {
		n := fetch()
		c.mu.Lock()
		c.cmds, c.at, c.fetching = n, time.Now(), false
		c.mu.Unlock()
	}()
	return cmds
}

// reset forgets the commands, the next bar asks the server.
func (c *labelCache) reset() {
	c.mu.Lock()
	c.cmds = nil
	c.mu.Unlock()
}

// shellTitle is the window title inside a shell. It lists the shells too,
// a local shell (a pseudo console) draws over the bar.
func (m *Model) shellTitle(cur *bgShell) string {
	var ids []string
	for _, s := range m.shells {
		switch {
		case s == cur:
			ids = append(ids, fmt.Sprintf("[%d]", s.ID))
		case !s.Exited():
			ids = append(ids, strconv.Itoa(s.ID))
		}
	}
	return fmt.Sprintf("ferry · %s · shells %s", m.shellPlace(cur), strings.Join(ids, " "))
}

// shellSummary is shown on the right of the status line: one number per
// shell, ● after the ones with output you have not seen yet.
func (m *Model) shellSummary() string {
	if len(m.shells) == 0 {
		return ""
	}
	var ids []string
	for _, s := range m.shells {
		id := strconv.Itoa(s.ID)
		if s.Unseen() {
			id += "●"
		}
		ids = append(ids, id)
	}
	return "shells " + strings.Join(ids, " ") + " · Ctrl+s t"
}
