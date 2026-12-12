//go:build !windows

package open

import (
	"os/exec"
	"runtime"
)

func defaultOpen(path string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.Command(name, path).Start()
}

// explorer opens dir in the file manager, it cannot select file.
func explorer(dir, _ string) error { return defaultOpen(dir) }
