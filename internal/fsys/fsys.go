// Package fsys puts local and remote (SFTP) file systems behind one interface.
//
// Each implementation owns its path syntax: local paths use the OS separator
// (\ on Windows), remote paths always use /. Code that carries a path from one
// file system to the other must never concatenate strings. It splits the path
// into components with Rel on the source and rebuilds it with JoinParts on the
// target. This is what makes Windows <-> Linux transfers work.
package fsys

import (
	"io"
	"io/fs"
	"time"
)

// Entry describes one directory entry.
type Entry struct {
	Name    string
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
	IsDir   bool // true for directories and for symlinks that point to directories
	IsLink  bool
}

// FS is the set of operations ferry needs from a file system.
type FS interface {
	Label() string
	IsRemote() bool
	// IsWindows reports whether the file system follows Windows naming rules
	// (case-insensitive, no <>:"/\|?* in names, no POSIX permissions).
	IsWindows() bool
	Home() (string, error)

	ReadDir(dir string) ([]Entry, error)
	Stat(p string) (Entry, error)  // follows symlinks
	Lstat(p string) (Entry, error) // does not follow symlinks
	Open(p string) (io.ReadSeekCloser, error)
	Create(p string) (io.WriteCloser, error) // truncates, keeps permissions of an existing file
	Mkdir(p string) error
	MkdirAll(p string) error
	Remove(p string) error // file or empty directory
	Rename(oldPath, newPath string) error
	Chmod(p string, mode fs.FileMode) error
	Chtimes(p string, mtime time.Time) error

	Join(elem ...string) string
	Dir(p string) string
	Base(p string) string
	Clean(p string) string
	IsAbs(p string) bool
	// Rel returns the components of target below base, or false if target
	// is not inside base. Rel(x, x) returns (nil, true).
	Rel(base, target string) ([]string, bool)
	// JoinParts appends path components to base using this file system's syntax.
	JoinParts(base string, parts []string) string
}

// RenameNoReplace renames o to n and fails if n exists, where Rename would
// overwrite it. On the server the plain SFTP rename makes that check itself,
// in one step (OpenSSH links the file and fails if the name is taken).
// Locally the check comes just before the rename.
func RenameNoReplace(f FS, o, n string) error {
	if r, ok := f.(*Remote); ok {
		c, err := r.client()
		if err != nil {
			return err
		}
		if err := c.Rename(o, n); err != nil {
			if _, serr := c.Lstat(n); serr == nil {
				return &fs.PathError{Op: "rename", Path: n, Err: fs.ErrExist}
			}
			return err
		}
		return nil
	}
	if _, err := f.Lstat(n); err == nil {
		return &fs.PathError{Op: "rename", Path: n, Err: fs.ErrExist}
	}
	return f.Rename(o, n)
}

func entryFromInfo(fi fs.FileInfo) Entry {
	return Entry{
		Name:    fi.Name(),
		Size:    fi.Size(),
		Mode:    fi.Mode(),
		ModTime: fi.ModTime(),
		IsDir:   fi.IsDir(),
		IsLink:  fi.Mode()&fs.ModeSymlink != 0,
	}
}
