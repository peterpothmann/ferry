//go:build windows

package shell

import (
	"os"

	"golang.org/x/sys/windows"
)

// prepareTerminal makes the console interpret escape sequences from the
// remote shell (colours, cursor movement).
func prepareTerminal() func() {
	h := windows.Handle(os.Stdout.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return func() {}
	}
	_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING|windows.ENABLE_PROCESSED_OUTPUT)
	return func() { _ = windows.SetConsoleMode(h, mode) }
}
