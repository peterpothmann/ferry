// Package shell runs commands in the directory of a pane, locally or on the
// server, and opens interactive shells there.
package shell

import (
	"context"
	"io"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Runner executes commands on one side.
type Runner interface {
	// Run executes command in dir and writes stdout and stderr to out.
	// A non-zero exit code is not an error. err is set if the command could
	// not run or was cancelled through ctx.
	Run(ctx context.Context, dir, command string, out io.Writer) (exitCode int, err error)
	// Shell returns an interactive shell in dir, for tea.Exec.
	Shell(dir string) tea.ExecCommand
}

// Quote quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
