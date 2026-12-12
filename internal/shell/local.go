package shell

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Local runs commands on this machine. Argv is the command prefix, the
// command line is appended as last argument (e.g. ["sh", "-c"]). For
// PowerShell only Argv[0] is used, see Run.
type Local struct {
	Argv []string
}

// NewLocal uses argv, or the platform default if argv is empty:
// PowerShell (pwsh if installed) on Windows, $SHELL -c elsewhere.
func NewLocal(argv []string) *Local {
	if len(argv) == 0 {
		argv = defaultLocal()
	}
	return &Local{Argv: argv}
}

func defaultLocal() []string {
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("pwsh"); err == nil {
			return []string{p}
		}
		return []string{"powershell.exe"}
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	return []string{sh, "-c"}
}

func isPowerShell(p string) bool {
	b := strings.ToLower(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
	return b == "powershell" || b == "pwsh"
}

func (l *Local) command(ctx context.Context, command string) *exec.Cmd {
	if isPowerShell(l.Argv[0]) {
		// -EncodedCommand would be the cleanest way to pass the script, but
		// Windows PowerShell 5.1 then writes stderr as CLIXML. Go quotes the
		// argument with the standard Windows rules, which PowerShell reads.
		// Progress records would also appear as CLIXML, so they are off.
		script := "[Console]::OutputEncoding = [Text.Encoding]::UTF8\n" +
			"$ProgressPreference = 'SilentlyContinue'\n" + command +
			"\nif ($LASTEXITCODE) { exit $LASTEXITCODE }"
		return exec.CommandContext(ctx, l.Argv[0], "-NoLogo", "-NoProfile", "-NonInteractive",
			"-Command", script)
	}
	return exec.CommandContext(ctx, l.Argv[0], append(l.Argv[1:], command)...)
}

func (l *Local) Run(ctx context.Context, dir, command string, out io.Writer) (int, error) {
	c := l.command(ctx, command)
	c.Dir = dir
	c.Stdout = out
	c.Stderr = out
	c.WaitDelay = 2 * time.Second
	err := c.Run()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (l *Local) Shell(dir string) tea.ExecCommand {
	var c *exec.Cmd
	switch {
	case isPowerShell(l.Argv[0]):
		c = exec.Command(l.Argv[0], "-NoLogo")
	case runtime.GOOS == "windows":
		c = exec.Command("cmd.exe")
	default:
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		c = exec.Command(sh)
	}
	c.Dir = dir
	return &osCmd{c}
}

// osCmd adapts exec.Cmd to tea.ExecCommand.
type osCmd struct{ *exec.Cmd }

func (c *osCmd) SetStdin(r io.Reader) {
	if c.Stdin == nil {
		c.Stdin = r
	}
}

func (c *osCmd) SetStdout(w io.Writer) {
	if c.Stdout == nil {
		c.Stdout = w
	}
}

func (c *osCmd) SetStderr(w io.Writer) {
	if c.Stderr == nil {
		c.Stderr = w
	}
}
