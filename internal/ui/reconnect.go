package ui

import (
	"fmt"
	"io"
	"os"
	"time"

	"ferry/internal/link"
	"ferry/internal/sshx"

	tea "github.com/charmbracelet/bubbletea"
)

// When the connection to the server breaks (VPN, WLAN, sleep), package link
// dials again in the background. The panes, tabs and links stay, they use
// the new connection as soon as it is there. Copies that the break
// interrupted wait and go on afterwards, files that arrived completely are
// not copied again. Shells on the server that run in tmux come back, the
// others end with the connection. A login
// that needs input (password, 2FA) gets the terminal, like at the start.

// Link is the connection to the server, see package link.
type Link interface {
	Events() <-chan link.Event
	Retry()
	Check() bool
	Login(pr sshx.Prompter) error
	Waiting() bool
}

type (
	linkEventMsg  struct{ e link.Event }
	loginDoneMsg  struct{ err error }
	linkCheckMsg  struct{ ok bool }
	offlineStatus struct {
		since time.Time
		tries int
		err   error
	}
)

func defaultWaitLink(l Link) tea.Cmd {
	ch := l.Events()
	return func() tea.Msg { return linkEventMsg{<-ch} }
}

func (m *Model) waitLink() tea.Cmd { return m.linkWait(m.link) }

func (m *Model) onLinkEvent(e link.Event) tea.Cmd {
	cmds := []tea.Cmd{m.waitLink()}
	switch e.State {
	case link.Down:
		if m.offline == nil {
			m.offline = &offlineStatus{since: time.Now()}
			m.setErr(fmt.Errorf("the connection to %s is gone, ferry reconnects in the background", m.host))
		}
		m.offline.tries, m.offline.err = e.Tries, e.Err
	case link.NeedLogin:
		if m.offline == nil {
			m.offline = &offlineStatus{since: time.Now()}
		}
		cmds = append(cmds, m.execLogin(&loginExec{link: m.link, host: m.host}, func(err error) tea.Msg {
			return loginDoneMsg{err}
		}))
	case link.Up:
		text := "connected to " + m.host + " again"
		if m.offline != nil {
			text += " after " + since(m.offline.since)
		}
		m.offline = nil
		m.setStatus(text)
		cmds = append(cmds, m.reload(0), m.reload(1), m.resumeTransfers(), m.reattachLost())
		if m.engine != nil {
			for _, l := range m.cfg.LinksFor(m.host) {
				m.engine.SyncNow(l.Name)
			}
		}
	}
	return tea.Batch(cmds...)
}

func since(t time.Time) string {
	d := time.Since(t).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

func (m *Model) onLoginDone(msg loginDoneMsg) {
	if msg.err != nil {
		m.setErr(fmt.Errorf("login failed: %w · Ctrl+r tries again", msg.err))
	}
}

// loginExec logs in again on the terminal, which tea.Exec has handed over.
type loginExec struct {
	link Link
	host string
}

func (*loginExec) SetStdin(io.Reader)  {}
func (*loginExec) SetStdout(io.Writer) {}
func (*loginExec) SetStderr(io.Writer) {}

func (l *loginExec) Run() error {
	fmt.Fprintf(os.Stderr, "\r\n[ferry] the connection to %s was gone, log in again.\r\n", l.host)
	return l.link.Login(sshx.NewTermPrompter())
}

// retryLink is Ctrl+r while the connection is gone: try at once.
func (m *Model) retryLink() bool {
	if m.link == nil || m.offline == nil {
		return false
	}
	m.link.Retry()
	m.setStatus("connecting to " + m.host + " …")
	return true
}

// offlineSummary is shown on the right of the status line while the
// connection is gone.
func (m *Model) offlineSummary() string {
	o := m.offline
	if o == nil {
		return ""
	}
	text := "offline " + since(o.since)
	if m.link.Waiting() {
		text += " · Ctrl+r log in"
	} else if o.tries > 0 {
		text += fmt.Sprintf(" · try %d · Ctrl+r", o.tries+1)
	}
	return errStyle.Render(text)
}

// stallTransfer keeps a transfer that the break interrupted. It reports
// false for other errors. If the connection still looks fine, Check asks the
// server: no answer starts the reconnect, an answer means the error had
// another cause.
func (m *Model) stallTransfer(x *transferState, err error) (bool, tea.Cmd) {
	if m.link == nil || x.stopping || m.offline == nil && !link.IsLost(err) {
		return false, nil
	}
	x.paused, x.pauseErr = true, err
	x.job.SkipSame = true
	m.setErr(fmt.Errorf("%s interrupted, the connection is gone: it goes on after the reconnect", x.verb()))
	if m.offline != nil {
		return true, nil
	}
	l := m.link
	return true, func() tea.Msg { return linkCheckMsg{ok: l.Check()} }
}

// onLinkCheck: the server answered after a transfer broke off. A short break
// is over already, the transfers go on.
func (m *Model) onLinkCheck(msg linkCheckMsg) tea.Cmd {
	if !msg.ok || m.offline != nil {
		return nil
	}
	return m.resumeTransfers()
}

func (m *Model) resumeTransfers() tea.Cmd {
	var cmds []tea.Cmd
	for _, x := range m.xfers {
		if x.paused {
			x.paused, x.pauseErr = false, nil
			cmds = append(cmds, m.runTransfer(x))
		}
	}
	if len(cmds) > 0 {
		m.setStatus(fmt.Sprintf("connected to %s again, %d transfer(s) go on", m.host, len(cmds)))
	}
	return tea.Batch(cmds...)
}
