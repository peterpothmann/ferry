package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/muesli/cancelreader"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// DetachKey is Ctrl+s, the default key back to ferry, see Keys. In a Linux
// terminal Ctrl+s would stop the output (XOFF), and in bash it searches the
// history forward, both rarely wanted.
const DetachKey = 0x13

// keepOutput is how much output a shell keeps, to show its screen again
// when ferry switches to it.
const keepOutput = 256 << 10

// pidMarker is printed by the start command before it execs the shell. ferry
// removes it from the output and uses the PID to find the shell's current
// directory.
const pidMarker = "\x1b]777;ferry-pid;"

// Session is an interactive shell that keeps running while ferry shows its
// panes. Attach connects it to the terminal until DetachKey or until the
// shell ends.
type Session struct {
	ID      int
	Dir     string // where it started
	Started time.Time

	stdin  io.Writer
	resize func(h, w int) error
	close  func() error

	mu      sync.Mutex
	out     io.Writer // the terminal while attached, nil in the background
	hist    []byte    // the last output, shown again on the next attach
	unseen  bool      // output arrived while in the background
	alt     bool      // a full-screen program (vim, less, htop) is running
	pid     int
	pending []byte       // output held back until the PID marker is complete
	tmux    string       // the tmux session it was started in, see tmux.go
	inTmux  bool         // the marker said that the shell runs in tmux
	tty     string       // the terminal of the tmux client, its name in tmux
	modes   map[int]bool // terminal modes the shell switched on (termModes)
	w, h    int          // the size of the terminal while attached
	// repaints: the shell draws its whole screen after a size change (a
	// pseudo console). Its output moves the cursor around instead of adding
	// lines, so attach lets it draw instead of showing the last lines.
	repaints bool

	done   chan struct{}
	marked chan struct{} // closed when the PID marker arrived or will not come
	quiet  time.Time     // output before this does not count as unseen (Quiet)
	// leaveMode ends the copy mode of tmux, see beforeInput. mouseUsed: a
	// mouse event went to the shell since the last key. keyCopy:
	// Shift/Ctrl+↑↓ went into the copy mode.
	leaveMode func()
	mouseUsed bool
	keyCopy   bool
	notify    chan struct{} // gets a value when unseen output starts
	err       error
}

// NewSession wraps a running shell: stdin receives keystrokes, stdout is
// read from now on, wait blocks until the shell ends, resize and closeFn
// change the PTY size and end the shell. Start uses it for SSH, tests use
// pipes.
func NewSession(id int, dir string, stdin io.Writer, stdout io.Reader, wait func() error,
	resize func(h, w int) error, closeFn func() error) *Session {
	s := &Session{ID: id, Dir: dir, Started: time.Now(), stdin: stdin, resize: resize, close: closeFn,
		done: make(chan struct{}), notify: make(chan struct{}, 1), marked: make(chan struct{})}
	go func() {
		b := make([]byte, 32<<10)
		for {
			n, err := stdout.Read(b)
			if n > 0 {
				s.output(b[:n])
			}
			if err != nil {
				break
			}
		}
	}()
	go func() {
		s.err = wait()
		close(s.done)
	}()
	return s
}

// Start opens a login shell with a PTY of h×w in dir on the server, in a
// new tmux session if the server has tmux (see tmux.go).
func (r *Remote) Start(id int, dir string, w, h int) (*Session, error) {
	if r.NoTmux {
		return r.open(id, dir, w, h, plainScript(dir))
	}
	name := r.tmuxName(id)
	s, err := r.open(id, dir, w, h, startScript(name, dir))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.tmux = name
	s.mu.Unlock()
	r.canLeaveMode(s)
	return s, nil
}

// open runs cmd with a PTY of h×w on the server.
func (r *Remote) open(id int, dir string, w, h int, cmd string) (*Session, error) {
	c, err := r.Client()
	if err != nil {
		return nil, err
	}
	ss, err := c.NewSession()
	if err != nil {
		return nil, err
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
	if err := ss.RequestPty("xterm-256color", h, w, modes); err != nil {
		ss.Close()
		return nil, fmt.Errorf("PTY: %w", err)
	}
	stdin, err := ss.StdinPipe()
	if err != nil {
		ss.Close()
		return nil, err
	}
	stdout, err := ss.StdoutPipe()
	if err != nil {
		ss.Close()
		return nil, err
	}
	ss.Stderr = io.Discard // with a PTY everything arrives on stdout
	if err := ss.Start(cmd); err != nil {
		ss.Close()
		return nil, err
	}
	return NewSession(id, dir, stdin, stdout, ss.Wait, ss.WindowChange, ss.Close), nil
}

// output passes shell output to the terminal, or keeps it while the shell
// is in the background.
func (s *Session) output(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	shellLogf("shell %d out shown=%v %q", s.ID, s.out != nil, b)
	if s.pid == 0 {
		b = s.takePID(b)
		if len(b) == 0 { // the marker alone is no output
			return
		}
	}
	s.trackAlt(b)
	s.trackModes(b)
	s.hist = append(s.hist, b...)
	if over := len(s.hist) - keepOutput; over > 0 {
		s.hist = s.hist[over:]
	}
	if s.out != nil {
		_, _ = s.out.Write(b)
		return
	}
	if !s.unseen && !time.Now().Before(s.quiet) {
		s.unseen = true
		select {
		case s.notify <- struct{}{}:
		default:
		}
	}
}

// takePID removes the PID marker, the first thing the start command
// prints. It returns nil while the marker is still incomplete.
func (s *Session) takePID(b []byte) []byte {
	s.pending = append(s.pending, b...)
	p := s.pending
	giveUp := func() []byte { // no marker, e.g. a shell without printf
		s.pid, s.pending = -1, nil
		close(s.marked)
		return p
	}
	n := min(len(p), len(pidMarker))
	if string(p[:n]) != pidMarker[:n] {
		return giveUp()
	}
	end := bytes.IndexByte(p, 0x07)
	if n < len(pidMarker) || end < 0 {
		if len(p) > 64 {
			return giveUp()
		}
		return nil
	}
	pid, tmux, tty, ok := parseMarker(string(p[len(pidMarker):end]))
	if !ok {
		return giveUp()
	}
	s.pid, s.inTmux, s.tty, s.pending = pid, tmux, tty, nil
	close(s.marked)
	return p[end+1:]
}

// trackAlt notes whether the shell switched to the alternate screen, so a
// full-screen program comes back as it was.
func (s *Session) trackAlt(b []byte) {
	on, off := -1, -1
	for _, seq := range []string{"\x1b[?1049h", "\x1b[?1047h", "\x1b[?47h"} {
		on = max(on, bytes.LastIndex(b, []byte(seq)))
	}
	for _, seq := range []string{"\x1b[?1049l", "\x1b[?1047l", "\x1b[?47l"} {
		off = max(off, bytes.LastIndex(b, []byte(seq)))
	}
	if on > off {
		s.alt = true
	} else if off > on {
		s.alt = false
	}
}

// termModes are the modes of the terminal that a shell may switch on and
// that must not stay on for ferry or the next shell: mouse reports (tmux
// with "mouse on", vim, htop), focus reports and bracketed paste. attach
// switches them off when it leaves a shell and on again when it returns.
var termModes = map[int]bool{1000: true, 1002: true, 1003: true, 1005: true, 1006: true, 1015: true,
	1004: true, 2004: true}

// trackModes notes the termModes switched by ESC[?Nh and ESC[?Nl, also in
// the form ESC[?N;Mh.
func (s *Session) trackModes(b []byte) {
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte("\x1b[?"))
		if j < 0 {
			return
		}
		k := i + j + 3
		end := k
		for end < len(b) && (b[end] >= '0' && b[end] <= '9' || b[end] == ';') {
			end++
		}
		if end < len(b) && (b[end] == 'h' || b[end] == 'l') {
			for _, f := range strings.Split(string(b[k:end]), ";") {
				if n, err := strconv.Atoi(f); err == nil && termModes[n] {
					if s.modes == nil {
						s.modes = map[int]bool{}
					}
					s.modes[n] = b[end] == 'h'
				}
			}
		}
		i = end
	}
}

// modeSeq switches the termModes that are on in the shell on or off.
func (s *Session) modeSeq(on bool) []byte {
	var out []byte
	c := byte('l')
	if on {
		c = 'h'
	}
	for n, set := range s.modes {
		if set {
			out = append(out, fmt.Sprintf("\x1b[?%d%c", n, c)...)
		}
	}
	return out
}

// beforeInput runs before input goes to the shell. tmux may be in its copy
// mode, where keys move the selection instead of reaching the shell:
//   - after the mouse (a selection, or scrolled back with the wheel). The
//     first key ends the copy mode and goes to the shell, so you can type
//     on, ↑ brings the last command. Only Esc (ends it in tmux) and
//     Shift/Ctrl+↑↓ (mark lines) go to tmux.
//   - after Shift/Ctrl+↑↓ (copying with the keyboard, see tmuxBindings).
//     Arrows, PgUp/PgDn, Home/End move there, y, Enter and Esc end it in
//     tmux. Any other key ends it first and goes to the shell.
func (s *Session) beforeInput(b []byte) {
	if s.leaveMode == nil || len(b) == 0 {
		return
	}
	mouse := mouseSeq.Match(b)
	keys := nonKeys.ReplaceAll(b, nil)
	s.mu.Lock()
	leave := false
	switch {
	case len(keys) == 0:
	case copyMarkKeys.Match(keys):
		s.mouseUsed, s.keyCopy = false, true
	case s.keyCopy && copyMoveKeys.Match(keys):
	case s.keyCopy && copyEndKeys.Match(keys), string(keys) == "\x1b":
		s.mouseUsed, s.keyCopy = false, false
	default:
		leave = s.mouseUsed || s.keyCopy
		s.mouseUsed, s.keyCopy = false, false
	}
	if mouse { // also with a key in the same read: the next key checks
		s.mouseUsed, s.keyCopy = true, false
	}
	s.mu.Unlock()
	if leave {
		s.leaveMode()
	}
}

// mouseSeq is a mouse report in the SGR form tmux asks for, nonKeys are the
// reports that are no keys: mouse and focus. copyMarkKeys are Shift/Ctrl+↑↓,
// which mark lines in the copy mode of tmux, copyMoveKeys the keys that
// move there (arrows, also with Shift or Ctrl, PgUp, PgDn, Home, End),
// copyEndKeys are y, Enter and Esc.
var (
	mouseSeq     = regexp.MustCompile(`\x1b\[<\d+;\d+;\d+[Mm]`)
	nonKeys      = regexp.MustCompile(`\x1b\[<\d+;\d+;\d+[Mm]|\x1b\[[IO]`)
	copyMarkKeys = regexp.MustCompile(`^(?:\x1b\[1;[25][AB])+$`)
	copyMoveKeys = regexp.MustCompile(`^(?:\x1b\[(?:1;[25])?[ABCDHF]|\x1bO[ABCDHF]|\x1b\[[1456](?:;[25])?~)+$`)
	copyEndKeys  = regexp.MustCompile(`^(?:y|\r|\x1b)$`)
)

// Quiet keeps output during the next d from counting as unseen: a redraw
// that ferry caused itself, such as tmux drawing its status lines again.
func (s *Session) Quiet(d time.Duration) {
	s.mu.Lock()
	s.quiet = time.Now().Add(d)
	s.mu.Unlock()
}

// Redraw makes a full-screen program, such as tmux, draw its screen again
// if the shell is shown now.
func (s *Session) Redraw() {
	s.mu.Lock()
	shown, w, h := s.out != nil, s.w, s.h
	s.mu.Unlock()
	if !shown || w == 0 {
		return
	}
	_ = s.resize(h, max(w-1, 1))
	_ = s.resize(h, w)
}

// clientTTY is the terminal of the tmux client, "" if not known.
func (s *Session) clientTTY() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tty
}

// waitMarker waits up to d for the PID marker, which a server shell in tmux
// prints once its session exists.
func (s *Session) waitMarker(d time.Duration) {
	select {
	case <-s.marked:
	case <-s.done:
	case <-time.After(d):
	}
}

// Tmux is the name of the tmux session the shell runs in, "" if it does not
// run in tmux (no tmux on the server, a local shell, the marker has not
// arrived yet).
func (s *Session) Tmux() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inTmux {
		return ""
	}
	return s.tmux
}

// Kept reports whether the shell outlives ferry, see Remote.Keep.
func (s *Session) Kept() bool { return strings.HasPrefix(s.Tmux(), keptPrefix) }

// Lost reports whether the shell ended without an exit status, which means
// that the connection broke. Its tmux session may still be there.
func (s *Session) Lost() bool {
	if !s.Exited() {
		return false
	}
	var ee *ssh.ExitError
	return s.err != nil && !errors.As(s.err, &ee) && !errors.Is(s.err, io.EOF)
}

// setPID gives the process ID of a shell whose start ferry saw itself.
func (s *Session) setPID(pid int) {
	s.mu.Lock()
	s.pid = pid
	s.mu.Unlock()
}

// PID is the process ID of the shell, 0 if not known.
func (s *Session) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.pid, 0)
}

// Unseen reports output that arrived while the shell was in the background.
func (s *Session) Unseen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unseen
}

// Done is closed when the shell has ended.
func (s *Session) Done() <-chan struct{} { return s.done }

// Notify gets a value when output arrives in the background after the shell
// was last attached.
func (s *Session) Notify() <-chan struct{} { return s.notify }

// Exited reports whether the shell has ended.
func (s *Session) Exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Close ends the shell.
func (s *Session) Close() error { return s.close() }

// Attach connects the shell to the console until one of keys or until the
// shell ends (Exited). The screen is cleared and shows bar, a line with the
// tabs, above the last output of the shell. A full-screen program is not
// cleared, it draws itself again. title becomes the title of the window.
func (s *Session) Attach(keys Keys, bar, title string) (Action, error) {
	restoreTerm := prepareTerminal()
	defer restoreTerm()
	cr, err := cancelreader.NewReader(os.Stdin)
	if err != nil {
		return Exited, err
	}
	defer cr.Close()
	var in io.Reader = cr
	if log := keyLog(); log != nil {
		defer log.Close()
		in = &loggingReader{r: cr, w: log}
	}
	outFd := int(os.Stdout.Fd())
	size := func() (int, int) {
		w, h, err := term.GetSize(outFd)
		if err != nil {
			return 80, 24
		}
		return w, h
	}
	return s.attach(in, func() { cr.Cancel() }, os.Stdout, size, keys, bar, title)
}

var (
	shellLogOnce sync.Once
	shellLogMu   sync.Mutex
	shellLogFile *os.File
)

// shellLogf writes a line to the file of FERRY_SHELLLOG ("1":
// ferry-shell.log in the temp directory): what the shells send to the
// terminal and what ferry does with it, to find out why a shell does not
// show as it should.
func shellLogf(format string, a ...any) {
	shellLogOnce.Do(func() {
		p := os.Getenv("FERRY_SHELLLOG")
		if p == "" {
			return
		}
		if p == "1" {
			p = filepath.Join(os.TempDir(), "ferry-shell.log")
		}
		shellLogFile, _ = os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	})
	if shellLogFile == nil {
		return
	}
	shellLogMu.Lock()
	defer shellLogMu.Unlock()
	fmt.Fprintf(shellLogFile, time.Now().Format("15:04:05.000")+" "+format+"\n", a...)
}

// keyLog opens the file of FERRY_KEYLOG ("1": ferry-keys.log in the temp
// directory). It lists what the terminal sends while a shell is attached,
// to find out how it sends a key.
func keyLog() *os.File {
	p := os.Getenv("FERRY_KEYLOG")
	if p == "" {
		return nil
	}
	if p == "1" {
		p = filepath.Join(os.TempDir(), "ferry-keys.log")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil
	}
	return f
}

type loggingReader struct {
	r io.Reader
	w io.Writer
}

func (l *loggingReader) Read(b []byte) (int, error) {
	n, err := l.r.Read(b)
	if n > 0 {
		fmt.Fprintf(l.w, "%s %q\n", time.Now().Format("15:04:05.000"), b[:n])
	}
	return n, err
}

// screen is what the terminal shows when the shell is attached: the bar
// above the last lines of output since the last full-screen program, as
// many as fit. A full-screen program gets its screen back and draws itself
// again after the size change in attach.
func (s *Session) screen(bar string, h int) []byte {
	if s.alt {
		return []byte("\x1b[?1049h")
	}
	out := []byte("\x1b[H\x1b[2J")
	if s.repaints { // it would draw over the bar at once
		return out
	}
	rows := h
	if bar != "" {
		out = append(out, bar+"\r\n"...)
		rows--
	}
	hist := s.hist
	for _, seq := range []string{"\x1b[?1049l", "\x1b[?1047l", "\x1b[?47l"} {
		if i := bytes.LastIndex(hist, []byte(seq)); i >= 0 {
			hist = hist[i+len(seq):]
		}
	}
	start, lines := len(hist), 0
	for start > 0 {
		if hist[start-1] == '\n' {
			if lines++; lines == rows {
				break
			}
		}
		start--
	}
	return append(out, hist[start:]...)
}

// attach is Attach with the terminal passed in, for tests.
func (s *Session) attach(in io.Reader, cancel func(), out io.Writer, size func() (w, h int), keys Keys,
	bar, title string) (Action, error) {
	w, h := size()
	s.mu.Lock()
	if title != "" {
		fmt.Fprintf(out, "\x1b]0;%s\x07", title)
	}
	scr, modes := s.screen(bar, h), s.modeSeq(true)
	_, _ = out.Write(scr)
	_, _ = out.Write(modes)
	s.unseen, s.out = false, out
	alt, repaints := s.alt, s.repaints
	shellLogf("shell %d attach %dx%d alt=%v tmux=%q tty=%q screen=%q modes=%q", s.ID, w, h, alt, s.tmux, s.tty, scr, modes)
	s.w, s.h = w, h
	s.mu.Unlock()
	_ = s.resize(h, w)
	// Full-screen programs (tmux, vim) and pseudo consoles draw again after
	// a size change. What they drew in the background is not on the screen.
	if alt || repaints {
		_ = s.resize(h, max(w-1, 1))
		_ = s.resize(h, w)
	}

	act := make(chan Action, 1)
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		b := make([]byte, 1024)
		for {
			n, err := in.Read(b)
			if i, _, a := keys.match(b[:n]); i >= 0 {
				s.beforeInput(b[:i])
				_, _ = s.stdin.Write(b[:i])
				act <- a
				return
			}
			if n > 0 {
				s.beforeInput(b[:n])
				if _, werr := s.stdin.Write(b[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	result := Exited
loop:
	for {
		select {
		case result = <-act:
			break loop
		case <-s.done:
			break loop
		case <-tick.C:
			if nw, nh := size(); nw != w || nh != h {
				w, h = nw, nh
				s.mu.Lock()
				s.w, s.h = w, h
				s.mu.Unlock()
				_ = s.resize(h, w)
			}
		}
	}
	cancel()
	<-inputDone // no keystroke may get lost between the shell and ferry
	s.mu.Lock()
	s.out = nil
	_, _ = out.Write(s.modeSeq(false))
	s.mu.Unlock()
	if result != Exited {
		return result, nil
	}
	var ee *ssh.ExitError
	if s.err == nil || errors.As(s.err, &ee) || errors.Is(s.err, io.EOF) {
		return Exited, nil
	}
	return Exited, s.err
}
