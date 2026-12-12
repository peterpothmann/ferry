//go:build !windows

package shell

import (
	"os"

	"golang.org/x/term"
)

// prepareTerminal puts the terminal into raw mode, the remote PTY does the
// line editing and echo.
func prepareTerminal() func() {
	fd := int(os.Stdin.Fd())
	st, err := term.MakeRaw(fd)
	if err != nil {
		return func() {}
	}
	return func() { _ = term.Restore(fd, st) }
}
