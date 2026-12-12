// Package transfer copies and moves files and directory trees between two
// fsys.FS implementations.
package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"time"

	"ferry/internal/fsys"
)

// Job describes one copy or move.
type Job struct {
	Src, Dst fsys.FS
	Sources  []string // paths in Src
	DstDir   string   // directory in Dst
	Move     bool     // delete Sources after every item was copied
	// Names gives a source a different name in DstDir, e.g. "a copy.txt"
	// for a duplicate in the same directory. Sources without an entry keep
	// their name.
	Names map[string]string
	// SkipSame leaves a file alone whose target has the same size and
	// modification time, so an interrupted job goes on where it stopped. Copies
	// set the time of the target last, a half-written file never matches.
	SkipSame bool
}

// topName is the name source s gets in DstDir, before Windows adaptation.
func (j Job) topName(s string) string {
	if n, ok := j.Names[s]; ok {
		return n
	}
	return j.Src.Base(s)
}

// Progress is reported during Run.
type Progress struct {
	File       string
	BytesDone  int64
	BytesTotal int64
	FilesDone  int
	FilesTotal int
}

// Result summarises a finished Run.
type Result struct {
	Files   int
	Skipped int // SkipSame: files that were there already
	Bytes   int64
	Renamed []string // "old → new" for names adapted to Windows
	Removed bool     // sources were deleted (move)
	Elapsed time.Duration
	Err     error
}

type item struct {
	src, dst string
	isDir    bool
	size     int64
	mode     fs.FileMode // 0 = do not set
	mtime    time.Time
}

type planner struct {
	j       Job
	items   []item
	renamed []string
	used    map[string]map[string]bool // dst dir -> lower-case names (Windows targets only)
}

func newPlanner(j Job) *planner {
	return &planner{j: j, used: map[string]map[string]bool{}}
}

// targetName returns the name an entry gets in dstDir. For Windows targets it
// replaces forbidden characters and resolves names that differ only in case.
func (p *planner) targetName(dstDir, name string) string {
	if !p.j.Dst.IsWindows() {
		return name
	}
	used := p.used[dstDir]
	if used == nil {
		used = map[string]bool{}
		p.used[dstDir] = used
	}
	out := nextWindowsName(used, name)
	if out != name {
		p.renamed = append(p.renamed, name+" → "+out)
	}
	return out
}

func (p *planner) add(ctx context.Context, src string, e fsys.Entry, dstDir string, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 64 {
		return fmt.Errorf("%s: nested too deeply (symlink loop?)", src)
	}
	name := p.j.Src.Base(src)
	if depth == 0 {
		name = p.j.topName(src)
	}
	dst := p.j.Dst.Join(dstDir, p.targetName(dstDir, name))
	it := item{src: src, dst: dst, isDir: e.IsDir, size: e.Size, mode: e.Mode.Perm(), mtime: e.ModTime}
	if e.IsLink {
		it.mode = 0 // permissions of the link itself are meaningless
	}
	p.items = append(p.items, it)
	if !e.IsDir {
		return nil
	}
	children, err := p.j.Src.ReadDir(src)
	if err != nil {
		return err
	}
	sort.Slice(children, func(a, b int) bool { return children[a].Name < children[b].Name })
	for _, c := range children {
		if err := p.add(ctx, p.j.Src.Join(src, c.Name), c, dst, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// sortedSources orders the sources by name, the same order WindowsNames uses,
// so a copy and a later comparison agree on adapted names.
func sortedSources(j Job) []string {
	s := append([]string(nil), j.Sources...)
	sort.SliceStable(s, func(a, b int) bool { return j.Src.Base(s[a]) < j.Src.Base(s[b]) })
	return s
}

// Conflicts returns the names of top-level targets that already exist in DstDir.
func Conflicts(j Job) []string {
	p := newPlanner(j)
	var out []string
	for _, s := range sortedSources(j) {
		name := p.targetName(j.DstDir, j.topName(s))
		if _, err := j.Dst.Stat(j.Dst.Join(j.DstDir, name)); err == nil {
			out = append(out, name)
		}
	}
	return out
}

// Run executes the job. report may be nil. It is called at most every 100 ms
// and after each finished file.
func Run(ctx context.Context, j Job, report func(Progress)) Result {
	start := time.Now()
	var res Result
	done := func() Result { res.Elapsed = time.Since(start); return res }

	p := newPlanner(j)
	for _, s := range sortedSources(j) {
		e, err := j.Src.Stat(s)
		if j.SkipSame && j.Move && errors.Is(err, fs.ErrNotExist) { // moved before the break
			continue
		}
		if err == nil {
			err = p.add(ctx, s, e, j.DstDir, 0)
		}
		if err != nil {
			res.Err = err
			return done()
		}
	}
	res.Renamed = p.renamed

	pr := Progress{}
	for _, it := range p.items {
		if !it.isDir {
			pr.BytesTotal += it.size
			pr.FilesTotal++
		}
	}
	tick := throttle(report)
	tick(pr, true)

	for _, it := range p.items {
		if err := ctx.Err(); err != nil {
			res.Err = fmt.Errorf("cancelled")
			return done()
		}
		if it.isDir {
			if err := j.Dst.MkdirAll(it.dst); err != nil {
				res.Err = fmt.Errorf("creating directory %s: %w", it.dst, err)
				return done()
			}
			continue
		}
		pr.File = it.src
		if j.SkipSame && sameFile(j.Dst, it) {
			res.Skipped++
			pr.BytesDone += it.size
			pr.FilesDone++
			tick(pr, true)
			continue
		}
		n, err := copyFile(ctx, j, it, func(d int64) { pr.BytesDone += d; tick(pr, false) })
		res.Bytes += n
		if err != nil {
			if ctx.Err() != nil {
				err = fmt.Errorf("cancelled")
			}
			res.Err = fmt.Errorf("%s: %w", it.src, err)
			return done()
		}
		res.Files++
		pr.FilesDone++
		tick(pr, true)
	}

	// Directory mtimes last, writing files into them changes the mtime.
	for i := len(p.items) - 1; i >= 0; i-- {
		if it := p.items[i]; it.isDir {
			_ = j.Dst.Chtimes(it.dst, it.mtime)
		}
	}

	if j.Move {
		for _, s := range j.Sources {
			if err := RemoveAll(ctx, j.Src, s); err != nil && !(j.SkipSame && errors.Is(err, fs.ErrNotExist)) {
				res.Err = fmt.Errorf("deleting source %s: %w", s, err)
				return done()
			}
		}
		res.Removed = true
	}
	return done()
}

// sameFile reports a target that a copy already finished. SFTP keeps whole
// seconds, so the times are compared in seconds.
func sameFile(dst fsys.FS, it item) bool {
	e, err := dst.Stat(it.dst)
	return err == nil && !e.IsDir && e.Size == it.size && e.ModTime.Unix() == it.mtime.Unix()
}

func copyFile(ctx context.Context, j Job, it item, add func(int64)) (int64, error) {
	return copyData(ctx, j.Src, j.Dst, it.src, it.dst, it.mode, it.mtime, add)
}

// CopyFile copies one regular file. The parent directory of dstPath must
// exist. Modification time and, between POSIX systems, permissions are kept.
// add may be nil.
func CopyFile(ctx context.Context, src, dst fsys.FS, srcPath, dstPath string, add func(int64)) (int64, error) {
	e, err := src.Stat(srcPath)
	if err != nil {
		return 0, err
	}
	if e.IsDir {
		return 0, fmt.Errorf("%s is a directory", srcPath)
	}
	return copyData(ctx, src, dst, srcPath, dstPath, e.Mode.Perm(), e.ModTime, add)
}

func copyData(ctx context.Context, src, dst fsys.FS, srcPath, dstPath string, mode fs.FileMode, mtime time.Time, add func(int64)) (int64, error) {
	if add == nil {
		add = func(int64) {}
	}
	in, err := src.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := dst.Create(dstPath)
	if err != nil {
		return 0, err
	}
	c := &counter{ctx: ctx, add: add}
	var n int64
	// Wrap only the local side, so the SFTP file keeps its concurrent
	// WriteTo (download) or ReadFrom (upload).
	if src.IsRemote() {
		n, err = io.Copy(&countingWriter{w: out, c: c}, in)
	} else {
		n, err = io.Copy(out, &countingReader{r: in, c: c})
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = dst.Remove(dstPath) // do not leave half-written files behind
		return n, err
	}
	// Copy permissions only between POSIX systems. An overwritten file keeps
	// its own permissions (O_TRUNC does not change them), so an existing
	// script stays executable when edited on Windows and uploaded again.
	if mode != 0 && !src.IsWindows() && !dst.IsWindows() {
		_ = dst.Chmod(dstPath, mode)
	}
	_ = dst.Chtimes(dstPath, mtime)
	return n, nil
}

// RemoveAll deletes p and, for directories, everything below it. Symlinks
// are removed, never followed.
func RemoveAll(ctx context.Context, f fsys.FS, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e, err := f.Lstat(p)
	if err != nil {
		return err
	}
	if e.IsDir && !e.IsLink {
		children, err := f.ReadDir(p)
		if err != nil {
			return err
		}
		for _, c := range children {
			if err := RemoveAll(ctx, f, f.Join(p, c.Name)); err != nil {
				return err
			}
		}
	}
	return f.Remove(p)
}

type counter struct {
	ctx context.Context
	add func(int64)
}

type countingWriter struct {
	w io.Writer
	c *counter
}

func (cw *countingWriter) Write(b []byte) (int, error) {
	if err := cw.c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := cw.w.Write(b)
	cw.c.add(int64(n))
	return n, err
}

type countingReader struct {
	r io.Reader
	c *counter
}

func (cr *countingReader) Read(b []byte) (int, error) {
	if err := cr.c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := cr.r.Read(b)
	cr.c.add(int64(n))
	return n, err
}

func throttle(report func(Progress)) func(Progress, bool) {
	var last time.Time
	return func(p Progress, force bool) {
		if report == nil || (!force && time.Since(last) < 100*time.Millisecond) {
			return
		}
		last = time.Now()
		report(p)
	}
}
