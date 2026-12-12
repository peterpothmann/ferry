package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ferry/internal/render"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Running a command (":") streams its output into the viewer. "S" leaves
// the TUI for an interactive shell and comes back when it exits.

type runState struct {
	id     int
	pane   int
	cmd    string
	cancel context.CancelFunc
}

type (
	runOutputMsg struct {
		id   int
		data []byte
		ch   chan tea.Msg
	}
	runDoneMsg struct {
		id   int
		code int
		err  error
	}
	shellDoneMsg struct{ err error }
)

const (
	maxHistory     = 200
	maxOutputLines = 50000
)

// chanWriter forwards output chunks to the UI. Blocking sends give natural
// back-pressure on very chatty commands.
type chanWriter struct {
	id int
	ch chan tea.Msg
}

func (w chanWriter) Write(b []byte) (int, error) {
	w.ch <- runOutputMsg{id: w.id, data: append([]byte(nil), b...), ch: w.ch}
	return len(b), nil
}

func (m *Model) askRun() tea.Cmd {
	i := m.active
	if m.runners[i] == nil {
		m.setErr(errors.New("running commands is not available on this side"))
		return nil
	}
	if m.run != nil {
		m.setErr(errors.New("a command is still running"))
		return nil
	}
	cmd := m.openInput("Run in "+m.location(i), "", func(m *Model, line string) tea.Cmd {
		line = strings.TrimSpace(line)
		if line == "" {
			return nil
		}
		m.pushHistory(line)
		return m.startRun(i, line)
	})
	m.inputHistory = true
	m.histPos = len(m.cmdHistory)
	return cmd
}

func (m *Model) pushHistory(line string) {
	if n := len(m.cmdHistory); n > 0 && m.cmdHistory[n-1] == line {
		return
	}
	m.cmdHistory = append(m.cmdHistory, line)
	if len(m.cmdHistory) > maxHistory {
		m.cmdHistory = m.cmdHistory[len(m.cmdHistory)-maxHistory:]
	}
}

// historyKey handles up/down in the command input. It reports whether the
// key was consumed.
func (m *Model) historyKey(k string) bool {
	switch k {
	case "up":
		if m.histPos > 0 {
			m.histPos--
			m.input.SetValue(m.cmdHistory[m.histPos])
			m.input.CursorEnd()
		}
		return true
	case "down":
		if m.histPos < len(m.cmdHistory)-1 {
			m.histPos++
			m.input.SetValue(m.cmdHistory[m.histPos])
		} else {
			m.histPos = len(m.cmdHistory)
			m.input.SetValue("")
		}
		m.input.CursorEnd()
		return true
	}
	return false
}

func (m *Model) startRun(i int, line string) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.runSeq++
	id := m.runSeq
	ch := make(chan tea.Msg, 64)
	m.run = &runState{id: id, pane: i, cmd: line, cancel: cancel}
	m.viewer = &viewer{
		name:  "$ " + line,
		live:  true,
		match: -1,
		doc:   render.Document{Kind: m.location(i), Notes: []string{"running … (Ctrl+c stops)"}},
	}
	m.mode = modeViewer
	m.viewerReturn = modeNormal

	r, dir := m.runners[i], m.panes[i].cwd
	go func() {
		code, err := r.Run(ctx, dir, line, chanWriter{id: id, ch: ch})
		ch <- runDoneMsg{id: id, code: code, err: err}
	}()
	return waitFor(ch)
}

func (m *Model) onRunDone(msg runDoneMsg) tea.Cmd {
	if m.run == nil || msg.id != m.run.id {
		return nil
	}
	r := m.run
	m.run = nil

	var note string
	switch {
	case errors.Is(msg.err, context.Canceled):
		note = "stopped"
		m.setErr(fmt.Errorf("stopped: %s", r.cmd))
	case msg.err != nil:
		note = "error: " + msg.err.Error()
		m.setErr(fmt.Errorf("%s: %w", r.cmd, msg.err))
	case msg.code != 0:
		note = fmt.Sprintf("exit %d", msg.code)
		m.setErr(fmt.Errorf("exit %d: %s", msg.code, r.cmd))
	default:
		note = "exit 0"
		m.setStatus("✓ " + r.cmd)
	}
	if v := m.viewer; v != nil && v.live {
		v.live = false
		v.doc.Notes = []string{note}
		v.finishOutput()
	}
	return m.reload(r.pane) // the command may have created or deleted files
}

func (m *Model) openShell() tea.Cmd { return m.newShell(m.active) }

// openShellOnce runs a shell that ends with exit, for sides without
// background shells (local).
func (m *Model) openShellOnce(i int) tea.Cmd {
	r := m.runners[i]
	if r == nil {
		m.setErr(errors.New("a shell is not available on this side"))
		return nil
	}
	return tea.Exec(r.Shell(m.panes[i].cwd), func(err error) tea.Msg { return shellDoneMsg{err: err} })
}

// appendOutput adds a chunk of command output. The view follows new output
// as long as the user has not scrolled up.
func (v *viewer) appendOutput(b []byte, h int) {
	follow := v.atEnd(h)
	parts := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(v.outRaw) == 0 {
		v.outRaw = []string{""}
	}
	first := len(v.outRaw) - 1
	v.outRaw[first] += parts[0]
	v.outRaw = append(v.outRaw, parts[1:]...)

	if drop := len(v.outRaw) - maxOutputLines; drop > 0 {
		v.outRaw = v.outRaw[drop:]
		first = 0
		v.doc.Lines, v.doc.Plain = nil, nil
	}
	v.doc.Lines = v.doc.Lines[:min(first, len(v.doc.Lines))]
	v.doc.Plain = v.doc.Plain[:min(first, len(v.doc.Plain))]
	for _, raw := range v.outRaw[first:] {
		line := cleanOutputLine(raw)
		v.doc.Lines = append(v.doc.Lines, line)
		v.doc.Plain = append(v.doc.Plain, ansi.Strip(line))
	}
	if v.search != "" {
		v.refreshSearch()
	}
	if follow {
		v.toEnd(h)
	}
}

func (v *viewer) finishOutput() {
	if n := len(v.doc.Lines); n > 0 && v.doc.Plain[n-1] == "" { // trailing newline
		v.doc.Lines, v.doc.Plain = v.doc.Lines[:n-1], v.doc.Plain[:n-1]
	}
	if len(v.doc.Lines) == 0 {
		v.doc.Lines = []string{dimStyle.Render("(no output)")}
		v.doc.Plain = []string{"(no output)"}
	}
}

// cleanOutputLine keeps what a terminal would show for progress bars that
// redraw with \r, and expands tabs.
func cleanOutputLine(s string) string {
	s = strings.TrimRight(s, "\r")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:]
	}
	return strings.ReplaceAll(s, "\t", "    ")
}
