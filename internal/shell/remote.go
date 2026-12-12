package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/cancelreader"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// Remote runs commands over an existing SSH connection, so there is no
// second login (no second 2FA prompt).
type Remote struct {
	// Client returns the connection, asked for on every command: after a
	// break it is a new one.
	Client func() (*ssh.Client, error)
	// Wrap runs each command through a shell, e.g. "bash -lc". A login shell
	// loads /etc/profile, which is where clusters usually define `module`.
	// Empty means the user's default shell without login.
	Wrap string
	// NoTmux starts new shells without tmux (config server_shell_tmux =
	// false): they end with ferry and with a break of the connection.
	NoTmux bool

	tokenOnce sync.Once
	token     string // part of the tmux session names of this ferry, see tmux.go
}

func (r *Remote) commandLine(dir, command string) string {
	inner := "cd " + Quote(dir) + " && " + command
	if r.Wrap == "" {
		return inner
	}
	return r.Wrap + " " + Quote(inner)
}

func (r *Remote) Run(ctx context.Context, dir, command string, out io.Writer) (int, error) {
	c, err := r.Client()
	if err != nil {
		return -1, err
	}
	s, err := c.NewSession()
	if err != nil {
		return -1, err
	}
	defer s.Close()
	s.Stdout = out
	s.Stderr = out

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Signal(ssh.SIGTERM) // OpenSSH >= 7.9 forwards this
			s.Close()
		case <-done:
		}
	}()

	err = s.Run(r.commandLine(dir, command))
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return ee.ExitStatus(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (r *Remote) Shell(dir string) tea.ExecCommand {
	return &remoteShell{client: r.Client, dir: dir}
}

// remoteShell is an interactive login shell on the server with a PTY. It
// uses the console directly, tea.Exec has released it before Run.
type remoteShell struct {
	client func() (*ssh.Client, error)
	dir    string
}

func (*remoteShell) SetStdin(io.Reader)  {}
func (*remoteShell) SetStdout(io.Writer) {}
func (*remoteShell) SetStderr(io.Writer) {}

func (sh *remoteShell) Run() error {
	c, err := sh.client()
	if err != nil {
		return err
	}
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()

	outFd := int(os.Stdout.Fd())
	w, h, err := term.GetSize(outFd)
	if err != nil {
		w, h = 80, 24
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
	if err := s.RequestPty("xterm-256color", h, w, modes); err != nil {
		return fmt.Errorf("PTY: %w", err)
	}

	restoreTerm := prepareTerminal()
	defer restoreTerm()
	// cancelreader switches the console to raw VT input and, unlike a plain
	// read on stdin, can be stopped, so no keystroke is lost after the shell
	// ends.
	in, err := cancelreader.NewReader(os.Stdin)
	if err != nil {
		return err
	}
	defer in.Close()
	stdin, err := s.StdinPipe()
	if err != nil {
		return err
	}
	s.Stdout = os.Stdout
	s.Stderr = os.Stderr

	fmt.Fprintf(os.Stdout, "\r\n[ferry] shell in %s – type exit to return\r\n", sh.dir)
	cmd := "cd " + Quote(sh.dir) + ` 2>/dev/null; exec "${SHELL:-/bin/bash}" -l`
	if err := s.Start(cmd); err != nil {
		return err
	}

	go func() {
		_, _ = io.Copy(stdin, in)
	}()
	done := make(chan struct{})
	go func() { // forward terminal resizes
		t := time.NewTicker(300 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if nw, nh, err := term.GetSize(outFd); err == nil && (nw != w || nh != h) {
					w, h = nw, nh
					_ = s.WindowChange(h, w)
				}
			}
		}
	}()

	err = s.Wait()
	close(done)
	in.Cancel()
	var ee *ssh.ExitError
	if errors.As(err, &ee) { // the last command's exit code, not a failure
		return nil
	}
	return err
}
