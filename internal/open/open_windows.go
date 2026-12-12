//go:build windows

package open

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// defaultOpen uses ShellExecute directly. Going through "cmd /c start"
// would need cmd.exe quoting, which breaks on names with & or ^.
func defaultOpen(path string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

// explorer opens a folder with the "explore" verb. To select a file,
// explorer.exe needs /select,"path" exactly like this, which the quoting of
// os/exec does not produce, so the command line is written by hand. Windows
// paths cannot contain ", so the quotes are safe.
func explorer(dir, file string) error {
	if file == "" {
		verb, err := windows.UTF16PtrFromString("explore")
		if err != nil {
			return err
		}
		d, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		return windows.ShellExecute(0, verb, d, nil, nil, windows.SW_SHOWNORMAL)
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "explorer.exe")
	cmd := exec.Command(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + filepath.Join(dir, file) + `"`}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // explorer.exe ends with exit code 1 even when it worked
	return nil
}
