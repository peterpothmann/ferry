//go:build windows

package shell

import (
	"bytes"
	"io"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Start runs the local shell in a pseudo console (ConPTY), so it keeps
// running while ferry shows its panes, like the shells on the server.
func (l *Local) Start(id int, dir string, w, h int) (*Session, error) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	var pc windows.Handle
	err := windows.CreatePseudoConsole(windows.Coord{X: int16(w), Y: int16(h)}, inR, outW, 0, &pc)
	windows.CloseHandle(inR) // the pseudo console holds its own copies
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	proc, pid, err := startInConsole(pc, l.shellCommand(), dir)
	if err != nil {
		windows.ClosePseudoConsole(pc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	stdin := os.NewFile(uintptr(inW), "conpty-in")
	stdout := os.NewFile(uintptr(outR), "conpty-out")
	var once sync.Once
	end := func() {
		once.Do(func() {
			windows.ClosePseudoConsole(pc) // ends the output, the reader of the session stops
			windows.CloseHandle(proc)
			stdin.Close()
		})
	}
	wait := func() error {
		_, err := windows.WaitForSingleObject(proc, windows.INFINITE)
		end()
		return err
	}
	resize := func(h, w int) error {
		return windows.ResizePseudoConsole(pc, windows.Coord{X: int16(w), Y: int16(h)})
	}
	closeFn := func() error { return windows.TerminateProcess(proc, 1) }
	s := NewSession(id, dir, stdin, &modeFilter{r: stdout}, wait, resize, closeFn)
	s.setPID(int(pid))
	s.mu.Lock()
	s.repaints = true
	s.mu.Unlock()
	return s, nil
}

// shellCommand is the command line of the interactive local shell.
func (l *Local) shellCommand() string {
	if isPowerShell(l.Argv[0]) {
		return windows.EscapeArg(l.Argv[0]) + " -NoLogo"
	}
	return "cmd.exe"
}

func startInConsole(pc windows.Handle, cmdline, dir string) (windows.Handle, uint32, error) {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, 0, err
	}
	defer attrs.Delete()
	// The attribute value is the handle itself, not a pointer to it.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&pc)),
		unsafe.Sizeof(pc)); err != nil {
		return 0, 0, err
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Empty standard handles: otherwise the shell writes to the handles of
	// ferry (a pipe or the console), not to the pseudo console.
	si.Flags |= windows.STARTF_USESTDHANDLES
	cmd, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return 0, 0, err
	}
	var wd *uint16
	if dir != "" {
		if wd, err = windows.UTF16PtrFromString(dir); err != nil {
			return 0, 0, err
		}
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmd, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, nil, wd, &si.StartupInfo, &pi)
	if err != nil {
		return 0, 0, err
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, pi.ProcessId, nil
}

// conptyModes are switched on by a pseudo console for the terminal it
// thinks it talks to. Passed on, Windows Terminal would send every key as a
// win32-input-mode sequence, and focus changes as input, to ferry and to the
// panes after the shell. ferry sends plain keys, which the pseudo console
// understands as well.
var conptyModes = [][]byte{[]byte("\x1b[?9001h"), []byte("\x1b[?9001l"), []byte("\x1b[?1004h"), []byte("\x1b[?1004l")}

type modeFilter struct{ r io.Reader }

func (f *modeFilter) Read(b []byte) (int, error) {
	n, err := f.r.Read(b)
	out := b[:n]
	for _, m := range conptyModes {
		out = bytes.ReplaceAll(out, m, nil)
	}
	return copy(b, out), err
}
