//go:build !windows

// Package trash moves local files to the recycle bin of the system.
package trash

import "errors"

// Available reports whether path is on a drive with a recycle bin. Only
// Windows is supported so far.
func Available(path string) bool { return false }

// Recycle moves paths to the recycle bin.
func Recycle(paths []string) error { return errors.New("no recycle bin on this system") }
