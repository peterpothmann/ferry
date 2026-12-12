// Package trash moves local files to the recycle bin of the system.
package trash

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32         = windows.NewLazySystemDLL("shell32.dll")
	shFileOperation = shell32.NewProc("SHFileOperationW")
)

// shFileOpStruct is SHFILEOPSTRUCTW. On 64-bit Windows it has the natural
// alignment, which Go also uses.
type shFileOpStruct struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

const (
	foDelete            = 0x0003
	fofSilent           = 0x0004
	fofNoConfirmation   = 0x0010
	fofAllowUndo        = 0x0040
	fofNoErrorUI        = 0x0400
	fofWantNukeWarning  = 0x4000 // ask before deleting something too large for the recycle bin
	driveRemovable      = 2
	driveFixed          = 3
	errAnyOpAborted     = 0x4C7
	shFileOpErrCanceled = 0x75
)

// Available reports whether path is on a drive with a recycle bin: a local
// fixed or removable drive. Network drives and UNC paths have none, there
// Windows would delete for good without asking.
func Available(path string) bool {
	if strings.HasPrefix(path, `\\`) {
		return false
	}
	vol := filepath.VolumeName(path)
	if vol == "" {
		return false
	}
	root, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return false
	}
	t := windows.GetDriveType(root)
	return t == driveFixed || t == driveRemovable
}

// Recycle moves paths to the recycle bin. If an item is too large for it,
// Windows asks before it deletes that item for good.
func Recycle(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	// pFrom is a list of paths, each ended by NUL, the list by a second NUL
	var from []uint16
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		u, err := syscall.UTF16FromString(abs)
		if err != nil {
			return err
		}
		from = append(from, u...) // includes the NUL
	}
	from = append(from, 0)
	op := shFileOpStruct{
		wFunc:  foDelete,
		pFrom:  &from[0],
		fFlags: fofAllowUndo | fofNoConfirmation | fofSilent | fofNoErrorUI | fofWantNukeWarning,
	}
	r, _, _ := shFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	switch {
	case r == shFileOpErrCanceled || r == errAnyOpAborted || op.fAnyOperationsAborted != 0:
		return errors.New("cancelled")
	case r != 0:
		return syscall.Errno(r)
	}
	return nil
}
