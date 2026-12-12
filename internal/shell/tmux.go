package shell

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A server shell runs in a tmux session when the server has tmux, so it can
// outlive its SSH channel: after a break of the connection ferry attaches
// to it again, and a shell the user keeps (Keep) also survives the end of
// ferry. A session that is not kept ends with ferry, like a plain shell.
//
// The session of a shell is "ferry-<id>-<token>", the token differs for
// every run of ferry, so two ferry windows never share a name. A kept
// session is renamed to "ferry-kept-<id>-<token>". The name tells the next
// ferry what to bring back and what to remove, and "tmux ls" shows it.
// No name is the beginning of another one, so tmux, which also accepts the
// beginning of a name, always finds the right session.

const (
	tmuxPrefix = "ferry-"
	keptPrefix = "ferry-kept-"
)

// tmuxTimeout limits the short tmux commands ferry runs next to the shells.
const tmuxTimeout = 5 * time.Second

// KeptShell is a kept tmux session on the server, found at the start.
type KeptShell struct {
	Name string
	Dir  string // the directory of its active pane
}

// tmuxName is the session name of a new shell.
func (r *Remote) tmuxName(id int) string {
	r.tokenOnce.Do(func() {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		r.token = hex.EncodeToString(b)
	})
	return fmt.Sprintf("%s%d-%s", tmuxPrefix, id, r.token)
}

// tmuxOptions make the session look like a plain ferry shell: the tabs of
// ferry in the status line at the top (TmuxBar), no window list, the mouse
// wheel scrolls back. They go to tmux in one call, -q skips the options an
// old tmux does not know.
var tmuxOptions = []string{
	`set -q -t "$n" status-position top`,
	`set -q -t "$n" status-left-length 400`,
	`set -q -t "$n" status-left ''`,
	`set -q -t "$n" status-right ''`,
	`set -q -t "$n" status-style default`,
	`set -q -t "$n" status-bg default`,
	`set -q -t "$n" status-fg default`,
	`set -q -t "$n" mouse on`,
	`setw -q -t "$n:" window-status-format ''`,
	`setw -q -t "$n:" window-status-current-format ''`,
}

// attachScript prints the PID marker with the PID of the shell in the
// session, ";tmux" and the terminal of the tmux client (its name in tmux),
// then attaches. -d detaches other clients, such as one left over from a
// connection that broke.
const attachScript = `printf '\033]777;ferry-pid;%s;tmux;%s\007' "$(tmux display -p -t "$n:" '#{pane_pid}')" "$(tty)"; exec tmux attach -d -t "$n"`

// startScript is the command of a new server shell: a new tmux session in
// dir, or a plain login shell if the server has no tmux or tmux fails.
func startScript(name, dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "n=%s\n", Quote(name))
	fmt.Fprintf(&b, "if command -v tmux >/dev/null 2>&1 && (cd %s 2>/dev/null; tmux new-session -d -s \"$n\") >/dev/null 2>&1; then\n", Quote(dir))
	b.WriteString("  tmux " + strings.Join(tmuxOptions, ` \; `) + " >/dev/null 2>&1\n")
	b.WriteString("  tmux set-hook -t \"$n\" client-detached " + Quote(orphanHook(name)) + " >/dev/null 2>&1\n")
	b.WriteString("  " + tmuxBindings + "\n")
	b.WriteString("  " + attachScript + "\n")
	b.WriteString("fi\n")
	b.WriteString(plainScript(dir))
	return b.String()
}

// orphanAfter is how long a session that is not kept lives without ferry.
// ferry ends such sessions when it closes, but not when it is killed, for
// example when the terminal window closes. Within this time a reconnect
// still finds the session.
const orphanAfter = 5 * time.Minute

// orphanHook is the tmux command that runs when a client leaves the
// session: if no client came back after orphanAfter, the session ends. It
// names the session literally: after Keep renamed it, the name is gone and
// the hook does nothing. It never fails and prints nothing: tmux shows the
// output of a run-shell, and "returned 1", over the pane, where it takes
// the keys until q.
func orphanHook(name string) string {
	return fmt.Sprintf(`run-shell -b '(sleep %d; tmux has-session -t %s && [ -z "$(tmux list-clients -t %s)" ] && tmux kill-session -t %s) >/dev/null 2>&1; true'`,
		int(orphanAfter.Seconds()), name, name, name)
}

// rehookCmd gives sessions the orphanHook of today. A hook of an older ferry
// printed "returned 1" over the shell.
func rehookCmd(names []string) string {
	var cmds []string
	for _, n := range names {
		cmds = append(cmds, "tmux set-hook -t "+Quote(n)+" client-detached "+Quote(orphanHook(KeptName(n, false)))+" >/dev/null 2>&1")
	}
	cmds = append(cmds, tmuxBindings)
	return strings.Join(cmds, "; ") + "; true"
}

// tmuxBindings make the copy mode of tmux work like the viewer of ferry.
//
// Mouse: a selection stays on the screen after the button is released, as
// in a terminal without tmux. The text is copied at that moment (tmux sends
// it on to the Windows clipboard, set-clipboard). tmux would end the
// selection at once. A click on the live screen ends the copy mode, so keys
// go to the shell again. After scrolling back a click only clears the
// selection and the view stays where it is, so you can drag a new one.
//
// Keys: Shift+↑ or Ctrl+↑ at the prompt goes into the copy mode and marks
// the last line of output. There Shift/Ctrl+↑↓ mark whole lines (the first
// press the line under the cursor), ↑↓ move without marking, PgUp/PgDn
// scroll. y or Enter copy the marked lines and go back to the prompt,
// Esc goes back without copying. After the mouse ferry ends the copy mode
// itself at the first key (Session.beforeInput), so ↑ brings the last
// command and Enter runs it. In a full-screen program (vim, less)
// Shift/Ctrl+↑ go to the program.
//
// Key bindings hold for all sessions of the tmux server: other sessions
// keep the defaults of tmux, for both key tables (emacs and vi).
const tmuxBindings = `f='#{m:ferry-*,#{session_name}}'; ` +
	`for t in copy-mode copy-mode-vi; do ` +
	`tmux bind -T "$t" MouseDragEnd1Pane if -F "$f" 'send -X copy-selection-no-clear' 'send -X copy-pipe-and-cancel'; ` +
	`tmux bind -T "$t" MouseDown1Pane if -F "$f" "if -F '#{scroll_position}' 'send -X clear-selection' 'send -X cancel'" 'select-pane'; ` +
	`tmux bind -T "$t" Up if -F "$f" 'send -X clear-selection ; send -X cursor-up' 'send -X cursor-up'; ` +
	`tmux bind -T "$t" Down if -F "$f" 'send -X clear-selection ; send -X cursor-down' 'send -X cursor-down'; ` +
	`for k in S-Up C-Up; do tmux bind -T "$t" $k if -F "$f" "if -F '#{selection_present}' 'send -X cursor-up' 'send -X select-line'" 'send -X scroll-up'; done; ` +
	`for k in S-Down C-Down; do tmux bind -T "$t" $k if -F "$f" "if -F '#{selection_present}' 'send -X cursor-down' 'send -X select-line'" 'send -X scroll-down'; done; ` +
	`tmux bind -T "$t" y if -F "$f" "if -F '#{selection_present}' 'send -X copy-pipe-and-cancel' 'send -X cancel'"; ` +
	`tmux bind -T "$t" Enter if -F "$f" "if -F '#{selection_present}' 'send -X copy-pipe-and-cancel' 'send -X cancel'" 'send -X copy-pipe-and-cancel'; ` +
	`done >/dev/null 2>&1; ` +
	`for k in S-Up C-Up; do tmux bind -T root $k if -F "$f" "if -F '#{alternate_on}' 'send-keys $k' 'copy-mode ; send -X cursor-up ; send -X select-line'" "send-keys $k"; done >/dev/null 2>&1; ` +
	`tmux bind -T copy-mode Escape send -X cancel >/dev/null 2>&1; ` +
	`tmux bind -T copy-mode-vi Escape if -F "$f" 'send -X cancel' 'send -X clear-selection' >/dev/null 2>&1`

// plainScript is a login shell without tmux.
func plainScript(dir string) string {
	return `printf '\033]777;ferry-pid;%s\007' $$; cd ` + Quote(dir) + ` 2>/dev/null; exec "${SHELL:-/bin/bash}" -l`
}

// reattachScript attaches to an existing session. If it is gone, the shell
// ends with exit code 3 and says so.
func reattachScript(name string) string {
	return "n=" + Quote(name) + "\n" +
		"if tmux has-session -t \"$n\" 2>/dev/null; then\n  " + attachScript + "\nfi\n" +
		"echo \"ferry: the tmux session $n is gone\"; exit 3\n"
}

// Reattach connects to the tmux session name again, after a break of the
// connection or at the start of ferry. dir is where the shell is.
func (r *Remote) Reattach(id int, name, dir string, w, h int) (*Session, error) {
	s, err := r.open(id, dir, w, h, reattachScript(name))
	if err != nil {
		return nil, err
	}
	s.SetTmux(name) // also before the marker: it is a tmux session
	r.canLeaveMode(s)
	return s, nil
}

// canLeaveMode lets typing end the copy mode of the shell's tmux pane,
// see Session.beforeInput. It does nothing if the pane is not in a mode.
func (r *Remote) canLeaveMode(s *Session) {
	s.mu.Lock()
	s.leaveMode = func() {
		name := s.Tmux()
		if name == "" {
			return
		}
		t := Quote(name + ":")
		_, _ = r.raw("tmux if -F -t " + t + " '#{pane_in_mode}' " + Quote("send -X -t "+t+" cancel") + " >/dev/null 2>&1; true")
	}
	s.mu.Unlock()
}

// SetTmux notes that the shell runs in the tmux session name.
func (s *Session) SetTmux(name string) {
	s.mu.Lock()
	s.tmux, s.inTmux = name, true
	s.mu.Unlock()
}

// raw runs a short command on the server without the login wrapper, which
// tmux does not need and which can take a second on a cluster.
func (r *Remote) raw(command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxTimeout)
	defer cancel()
	var out bytes.Buffer
	code, err := (&Remote{Client: r.Client}).Run(ctx, "/", command, &out)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s", strings.TrimSpace(firstLine(out.String(), fmt.Sprintf("exit code %d", code))))
	}
	shellLogf("server %q: code %d err %v output %q", command, code, err, out.String())
	return out.String(), err
}

func firstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// KeptShells lists the kept sessions on the server. It removes the
// sessions of shells that were not kept and whose ferry is gone (no client
// attached), they would have ended with their ferry. idle > 0 makes sure
// that a watcher ends each kept session after idle at the prompt without
// ferry (see watchScript).
func (r *Remote) KeptShells(idle time.Duration) ([]KeptShell, error) {
	out, err := r.raw(`command -v tmux >/dev/null 2>&1 || exit 0; tmux -V; tmux ls -F '#{session_name} #{session_attached} #{pane_current_path}' 2>/dev/null; true`)
	if err != nil {
		return nil, err
	}
	kept, stale := parseSessions(out)
	if len(stale) > 0 {
		_ = r.EndTmux(stale)
	}
	var names []string
	for _, k := range kept {
		names = append(names, k.Name)
	}
	if len(names) > 0 {
		cmd := rehookCmd(names)
		if idle > 0 {
			cmd += "\n" + watchCmd(names, idle)
		}
		_, _ = r.raw(cmd)
	}
	return kept, nil
}

// parseSessions splits the lines of "tmux ls" into kept sessions and the
// stale sessions of shells that were not kept.
func parseSessions(out string) (kept []KeptShell, stale []string) {
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(strings.TrimRight(l, "\r"), " ", 3)
		if len(f) < 2 || !strings.HasPrefix(f[0], tmuxPrefix) {
			continue
		}
		dir := ""
		if len(f) == 3 {
			dir = f[2]
		}
		switch {
		case strings.HasPrefix(f[0], keptPrefix):
			kept = append(kept, KeptShell{Name: f[0], Dir: dir})
		case f[1] == "0":
			stale = append(stale, f[0])
		}
	}
	return kept, stale
}

// EndTmux ends the given sessions and the programs in them.
func (r *Remote) EndTmux(names []string) error {
	if len(names) == 0 {
		return nil
	}
	var cmds []string
	for _, n := range names {
		cmds = append(cmds, "tmux kill-session -t "+Quote(n)+" 2>/dev/null")
	}
	_, err := r.raw(strings.Join(cmds, "; ") + "; true")
	return err
}

// Keep keeps the shell after ferry ends (keep) or lets it end with ferry
// again. It renames the tmux session. idle > 0 ends a kept session that
// waited that long at the prompt without ferry, see watchScript.
func (r *Remote) Keep(s *Session, keep bool, idle time.Duration) error {
	old := s.Tmux()
	if old == "" {
		return fmt.Errorf("it does not run in tmux (is tmux installed on the server?)")
	}
	name := KeptName(old, keep)
	if name == old {
		return nil
	}
	if _, err := r.raw("tmux rename-session -t " + Quote(old) + " " + Quote(name)); err != nil {
		return err
	}
	s.SetTmux(name)
	if keep && idle > 0 {
		_, _ = r.raw(watchCmd([]string{name}, idle))
	}
	return nil
}

// watchTick is how often a watcher looks at its session.
var watchTick = 30 * time.Second

// watchScript watches the kept session $1: if no ferry is attached and no
// program runs in it (every shell waits at its prompt) for limit, it ends
// the session. A running job, also one started with &, keeps it. The
// watcher stops when the session ends or is not kept any more (renamed).
func watchScript(limit time.Duration) string {
	tick := int(watchTick.Seconds())
	return fmt.Sprintf(`n=$1; idle=0
while tmux has-session -t "$n" 2>/dev/null; do
  sleep %d
  busy=$(tmux list-clients -t "$n" 2>/dev/null)
  if [ -z "$busy" ]; then
    for p in $(tmux list-panes -s -t "$n" -F '#{pane_pid}' 2>/dev/null); do
      busy=$busy$(ps --ppid "$p" -o pid= 2>/dev/null)
    done
  fi
  if [ -n "$busy" ]; then idle=0; else idle=$((idle+%d)); fi
  if [ "$idle" -ge %d ]; then tmux kill-session -t "$n"; exit 0; fi
done`, tick, tick, int(limit.Seconds()))
}

// watchCmd starts a watcher for each session that has none yet. A watcher
// runs as "sh -c SCRIPT ferry-watch NAME", so pgrep finds it. The pattern
// [f]erry-watch does not find the shell that runs this command. The whole
// list runs in the background with its output away from the SSH channel,
// otherwise the command would only end with the watcher.
func watchCmd(names []string, limit time.Duration) string {
	var b strings.Builder
	b.WriteString("w=ferry-watch\n")
	for _, n := range names {
		fmt.Fprintf(&b, "(pgrep -u \"$(id -u)\" -f %s || nohup sh -c %s \"$w\" %s) </dev/null >/dev/null 2>&1 &\n",
			Quote("[f]erry-watch "+n+"$"), Quote(watchScript(limit)), Quote(n))
	}
	b.WriteString("true\n")
	return b.String()
}

// KeptName is the name of session name while it is kept (keep) or not.
func KeptName(name string, keep bool) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(name, keptPrefix), tmuxPrefix)
	if keep {
		return keptPrefix + rest
	}
	return tmuxPrefix + rest
}

// TmuxBar shows bar, in the format of the tmux status line, at the top of
// the shell's session, and lets tmux draw it at once.
func (r *Remote) TmuxBar(s *Session, bar string) error {
	s.waitMarker(3 * time.Second) // a new session may not exist yet
	name := s.Tmux()
	if name == "" {
		return nil
	}
	cmd := "tmux set -t " + Quote(name) + " status-left " + Quote(bar)
	tty := s.clientTTY()
	if tty != "" { // draw it all again, tmux would show the bar only at its next status update
		cmd += ` \; refresh-client -t ` + Quote(tty)
	}
	if _, err := r.raw(cmd + " >/dev/null"); err != nil {
		return err
	}
	if tty == "" {
		s.Redraw()
	}
	return nil
}

// Quick runs a short command on the server without the login wrapper and
// returns its output, for queries such as the commands running in the
// shells.
func (r *Remote) Quick(command string) (string, error) { return r.raw(command) }

// TmuxEscape protects text in the tmux status line: # starts a format and
// the line goes through strftime, which reads %.
func TmuxEscape(s string) string {
	return strings.NewReplacer("#", "##", "%", "%%").Replace(s)
}

// parseMarker reads the inside of the PID marker: "4711", or
// "4711;tmux;/dev/pts/3" with the terminal of the tmux client.
func parseMarker(s string) (pid int, tmux bool, tty string, ok bool) {
	p, rest, _ := strings.Cut(s, ";")
	pid, err := strconv.Atoi(p)
	if err != nil || pid <= 0 {
		return 0, false, "", false
	}
	kind, tty, _ := strings.Cut(rest, ";")
	if !strings.HasPrefix(tty, "/dev/") {
		tty = ""
	}
	return pid, kind == "tmux", tty, true
}
