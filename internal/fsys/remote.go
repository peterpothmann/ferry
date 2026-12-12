package fsys

import (
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

// Remote is a POSIX file system reached over SFTP. Paths always use /. The
// client is asked for on every call, so a connection that came back after a
// break is used at once.
type Remote struct {
	client func() (*sftp.Client, error)
	close  func() error
	label  string

	mu   sync.Mutex
	home string // the start directory, asked for once
}

// NewRemote uses c for ever, Close closes it.
func NewRemote(c *sftp.Client, label string) *Remote {
	return &Remote{client: func() (*sftp.Client, error) { return c, nil }, close: c.Close, label: label}
}

// NewRemoteFunc asks client for the SFTP client on every call. Close does
// nothing, the owner of the connection closes it.
func NewRemoteFunc(client func() (*sftp.Client, error), label string) *Remote {
	return &Remote{client: client, close: func() error { return nil }, label: label}
}

func (r *Remote) Close() error               { return r.close() }
func (r *Remote) Label() string              { return r.label }
func (r *Remote) IsRemote() bool             { return true }
func (r *Remote) IsWindows() bool            { return false }
func (r *Remote) Join(elem ...string) string { return path.Join(elem...) }
func (r *Remote) Dir(p string) string        { return path.Dir(p) }
func (r *Remote) Base(p string) string       { return path.Base(p) }
func (r *Remote) Clean(p string) string      { return path.Clean(p) }
func (r *Remote) IsAbs(p string) bool        { return path.IsAbs(p) }

// Home is the directory SFTP started in. It is kept, a new connection after a
// break starts in the same place.
func (r *Remote) Home() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.home != "" {
		return r.home, nil
	}
	c, err := r.client()
	if err != nil {
		return "", err
	}
	h, err := c.Getwd()
	if err == nil {
		r.home = h
	}
	return h, err
}

func (r *Remote) Mkdir(p string) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	return c.Mkdir(p)
}

func (r *Remote) MkdirAll(p string) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	return c.MkdirAll(p)
}

func (r *Remote) Remove(p string) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	return c.Remove(p)
}

func (r *Remote) Chmod(p string, m fs.FileMode) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	return c.Chmod(p, m)
}

func (r *Remote) Chtimes(p string, t time.Time) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	return c.Chtimes(p, t, t)
}

func (r *Remote) Rename(o, n string) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	// posix-rename overwrites an existing target, plain SFTP rename does not.
	if err := c.PosixRename(o, n); err == nil {
		return nil
	}
	return c.Rename(o, n)
}

func (r *Remote) ReadDir(dir string) ([]Entry, error) {
	c, err := r.client()
	if err != nil {
		return nil, err
	}
	infos, err := c.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		e := entryFromInfo(fi)
		if e.IsLink {
			if st, serr := c.Stat(path.Join(dir, fi.Name())); serr == nil {
				e.IsDir = st.IsDir()
				if !e.IsDir {
					e.Size = st.Size()
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (r *Remote) Stat(p string) (Entry, error) {
	c, err := r.client()
	if err != nil {
		return Entry{}, err
	}
	fi, err := c.Stat(p)
	if err != nil {
		return Entry{}, err
	}
	return entryFromInfo(fi), nil
}

func (r *Remote) Lstat(p string) (Entry, error) {
	c, err := r.client()
	if err != nil {
		return Entry{}, err
	}
	fi, err := c.Lstat(p)
	if err != nil {
		return Entry{}, err
	}
	return entryFromInfo(fi), nil
}

// Open returns an *sftp.File. Its WriteTo and large Reads issue concurrent
// requests, so callers should not hide it behind a wrapper when copying.
func (r *Remote) Open(p string) (io.ReadSeekCloser, error) {
	c, err := r.client()
	if err != nil {
		return nil, err
	}
	f, err := c.Open(p)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Create returns an *sftp.File. Its ReadFrom issues concurrent writes.
func (r *Remote) Create(p string) (io.WriteCloser, error) {
	c, err := r.client()
	if err != nil {
		return nil, err
	}
	f, err := c.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (r *Remote) Rel(base, target string) ([]string, bool) {
	base, target = path.Clean(base), path.Clean(target)
	if base == target {
		return nil, true
	}
	prefix := base
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if !strings.HasPrefix(target, prefix) {
		return nil, false
	}
	return strings.Split(strings.TrimPrefix(target, prefix), "/"), true
}

func (r *Remote) JoinParts(base string, parts []string) string {
	return path.Join(append([]string{base}, parts...)...)
}
