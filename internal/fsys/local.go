package fsys

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Local is the file system of the machine ferry runs on.
type Local struct{}

func NewLocal() Local { return Local{} }

func (Local) Label() string                       { return "local" }
func (Local) IsRemote() bool                      { return false }
func (Local) IsWindows() bool                     { return runtime.GOOS == "windows" }
func (Local) Home() (string, error)               { return os.UserHomeDir() }
func (Local) Mkdir(p string) error                { return os.Mkdir(p, 0o755) }
func (Local) MkdirAll(p string) error             { return os.MkdirAll(p, 0o755) }
func (Local) Remove(p string) error               { return os.Remove(p) }
func (Local) Rename(o, n string) error            { return os.Rename(o, n) }
func (Local) Join(elem ...string) string          { return filepath.Join(elem...) }
func (Local) Dir(p string) string                 { return filepath.Dir(p) }
func (Local) Base(p string) string                { return filepath.Base(p) }
func (Local) Clean(p string) string               { return filepath.Clean(p) }
func (Local) IsAbs(p string) bool                 { return filepath.IsAbs(p) }
func (Local) Chtimes(p string, t time.Time) error { return os.Chtimes(p, t, t) }

func (l Local) Chmod(p string, mode fs.FileMode) error {
	if l.IsWindows() {
		return nil // Windows only knows a read-only flag
	}
	return os.Chmod(p, mode)
}

func (Local) ReadDir(dir string) ([]Entry, error) {
	des, err := os.ReadDir(dir)
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		info, ierr := de.Info()
		if ierr != nil {
			continue
		}
		e := entryFromInfo(info)
		if e.IsLink {
			if st, serr := os.Stat(filepath.Join(dir, de.Name())); serr == nil {
				e.IsDir = st.IsDir()
				if !e.IsDir {
					e.Size = st.Size()
				}
			}
		}
		out = append(out, e)
	}
	return out, err
}

func (Local) Stat(p string) (Entry, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return Entry{}, err
	}
	return entryFromInfo(fi), nil
}

func (Local) Lstat(p string) (Entry, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return Entry{}, err
	}
	return entryFromInfo(fi), nil
}

func (Local) Open(p string) (io.ReadSeekCloser, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (Local) Create(p string) (io.WriteCloser, error) {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (Local) Rel(base, target string) ([]string, bool) {
	r, err := filepath.Rel(base, target) // case-insensitive on Windows
	if err != nil {
		return nil, false
	}
	if r == "." {
		return nil, true
	}
	parts := strings.Split(r, string(filepath.Separator))
	if parts[0] == ".." {
		return nil, false
	}
	return parts, true
}

func (Local) JoinParts(base string, parts []string) string {
	return filepath.Join(append([]string{base}, parts...)...)
}
