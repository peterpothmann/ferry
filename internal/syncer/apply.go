package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/transfer"
)

// ErrChanged means a file changed between comparison and apply.
var ErrChanged = errors.New("changed since the comparison, compare again")

// ApplyResult summarises Apply.
type ApplyResult struct {
	Done   int
	Failed []string // "rel: reason"
	Err    error    // set when cancelled
}

// Apply executes the action of every item. A failing item does not stop the
// others. base is updated for each successful item, the caller saves it.
func Apply(ctx context.Context, p Pair, items []Item, base *Baseline, bk *Backup, report func(done, total int, rel string)) ApplyResult {
	var todo []Item
	for _, it := range items {
		if it.Action != Skip && it.Allowed(it.Action) {
			todo = append(todo, it)
		}
	}
	var res ApplyResult
	for i, it := range todo {
		if report != nil {
			report(i, len(todo), it.Rel)
		}
		if err := ctx.Err(); err != nil {
			res.Err = errors.New("cancelled")
			return res
		}
		if err := p.apply(ctx, it, bk); err != nil {
			if ctx.Err() != nil {
				res.Err = errors.New("cancelled")
				return res
			}
			res.Failed = append(res.Failed, it.Rel+": "+err.Error())
			continue
		}
		p.record(it, base)
		res.Done++
	}
	return res
}

func (p Pair) paths(it Item) (lrel, rrel, lp, rp string) {
	lrel, rrel = it.LRel, it.RRel
	if lrel == "" {
		lrel = it.RLocal // Windows-safe name of a server file
		if lrel == "" {
			lrel = it.RRel
		}
	}
	if rrel == "" {
		rrel = it.LRel
	}
	return lrel, rrel, p.leftPath(lrel), p.rightPath(rrel)
}

// FilePaths returns the full path of an item on the local and the remote side.
func (p Pair) FilePaths(it Item) (local, remote string) {
	_, _, lp, rp := p.paths(it)
	return lp, rp
}

// unchanged checks that a file still has the state seen during Compare.
// want == nil means the file must not exist.
func unchanged(f fsys.FS, p string, want *Info) error {
	e, err := f.Stat(p)
	if want == nil {
		if err == nil {
			return ErrChanged
		}
		return nil
	}
	if err != nil {
		return ErrChanged
	}
	if !same(Info{Size: e.Size, MTime: e.ModTime.Unix()}, *want) {
		return ErrChanged
	}
	return nil
}

func (p Pair) apply(ctx context.Context, it Item, bk *Backup) error {
	lrel, rrel, lp, rp := p.paths(it)
	if it.Action == RenameRight || it.Action == RenameLeft {
		return p.rename(ctx, it, lp, rp)
	}
	if err := unchanged(p.Left, lp, it.L); err != nil {
		return fmt.Errorf("local file %w", err)
	}
	if err := unchanged(p.Right, rp, it.R); err != nil {
		return fmt.Errorf("server file %w", err)
	}
	switch it.Action {
	case ToRight:
		if it.R != nil {
			if err := bk.Save(ctx, p.Right, rp, "server", rrel); err != nil {
				return fmt.Errorf("backup: %w", err)
			}
		}
		return copyTo(ctx, p.Left, p.Right, lp, rp, func() error {
			if err := unchanged(p.Right, rp, it.R); err != nil {
				return fmt.Errorf("server file %w", err)
			}
			return nil
		})
	case ToLeft:
		if it.L != nil {
			if err := bk.Save(ctx, p.Left, lp, "local", lrel); err != nil {
				return fmt.Errorf("backup: %w", err)
			}
		}
		return copyTo(ctx, p.Right, p.Left, rp, lp, func() error {
			if err := unchanged(p.Left, lp, it.L); err != nil {
				return fmt.Errorf("local file %w", err)
			}
			return nil
		})
	case DeleteLeft:
		if err := bk.Save(ctx, p.Left, lp, "local", lrel); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		return p.Left.Remove(lp)
	case DeleteRight:
		if err := bk.Save(ctx, p.Right, rp, "server", rrel); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		return p.Right.Remove(rp)
	case KeepBoth:
		// The server version survives as a conflict copy next to the local
		// file, then the local version goes to the server.
		cp := p.leftPath(ConflictName(lrel, time.Now()))
		if err := copyTo(ctx, p.Right, p.Left, rp, cp, nil); err != nil {
			return err
		}
		return copyTo(ctx, p.Left, p.Right, lp, rp, func() error {
			if err := unchanged(p.Right, rp, it.R); err != nil {
				return fmt.Errorf("server file %w", err)
			}
			return nil
		})
	}
	return fmt.Errorf("unknown action %d", it.Action)
}

// rename follows a rename on one side: the old file on the other side gets
// the new name instead of being copied again. The content of both is
// compared first (sha256, on the server with sha256sum). If it differs, the
// new file is copied as a new file and the old one stays, as without rename
// detection. The new name must be free on the target, nothing is overwritten.
func (p Pair) rename(ctx context.Context, it Item, lp, rp string) error {
	src, dst := p.Left, p.Right // src holds the renamed file, dst the old copy
	newSrc, newDst, oldDst := lp, rp, p.rightPath(it.From)
	srcInfo, oldInfo := it.L, it.R
	where := "server"
	if it.Action == RenameLeft {
		src, dst = p.Right, p.Left
		newSrc, newDst, oldDst = rp, lp, p.leftPath(it.From)
		srcInfo, oldInfo = it.R, it.L
		where = "local"
	}
	if err := unchanged(src, newSrc, srcInfo); err != nil {
		return fmt.Errorf("renamed file %w", err)
	}
	if err := unchanged(dst, oldDst, oldInfo); err != nil {
		return fmt.Errorf("%s file %s %w", where, it.From, err)
	}
	free := func() error {
		if err := unchanged(dst, newDst, nil); err != nil {
			return fmt.Errorf("%s file %w", where, err)
		}
		return nil
	}
	if err := free(); err != nil {
		return err
	}
	same, err := p.sameContent(ctx, it)
	if err != nil {
		return err
	}
	if !same { // not the same file after all: copy it, keep the old one
		return copyTo(ctx, src, dst, newSrc, newDst, free)
	}
	if err := dst.MkdirAll(dst.Dir(newDst)); err != nil {
		return err
	}
	return dst.Rename(oldDst, newDst)
}

// Renamed reports, after Apply, whether a rename item renamed the old file.
// It did not when the content differed: then the file was copied and the
// old one is still there.
func (p Pair) Renamed(it Item) bool {
	var err error
	switch it.Action {
	case RenameRight:
		_, err = p.Right.Stat(p.rightPath(it.From))
	case RenameLeft:
		_, err = p.Left.Stat(p.leftPath(it.From))
	default:
		return false
	}
	return err != nil
}

// sameContent compares the renamed file with the old file on the other side.
func (p Pair) sameContent(ctx context.Context, it Item) (bool, error) {
	var local, serverRel string
	if it.Action == RenameRight {
		local, serverRel = p.leftPath(it.LRel), it.From
	} else {
		local, serverRel = p.leftPath(it.From), it.RRel
	}
	hl, err := hashFile(ctx, p.Left, local)
	if err != nil {
		return false, err
	}
	hr, err := p.hashRight(ctx, []string{serverRel})
	if err != nil {
		return false, err
	}
	return hl == hr[serverRel], nil
}

// PartPattern matches the temporary files copyTo writes. Scans skip them.
const PartPattern = ".ferry-*.part"

// copyTo writes to a temporary file next to the target and renames it over
// the target only when the copy is complete. An interrupted sync therefore
// never leaves a truncated or missing target, which the next comparison
// would take for a change or a deletion on that side.
//
// check runs right before the rename. It stops the copy if the target
// changed while the data was transferred, e.g. because the user saved it.
func copyTo(ctx context.Context, src, dst fsys.FS, sp, dp string, check func() error) error {
	if err := dst.MkdirAll(dst.Dir(dp)); err != nil {
		return err
	}
	tmp := dst.Join(dst.Dir(dp), ".ferry-"+dst.Base(dp)+".part")
	old, oldErr := dst.Stat(dp)
	if _, err := transfer.CopyFile(ctx, src, dst, sp, tmp, nil); err != nil {
		return err // CopyFile removes the partial file
	}
	// A new file does not inherit the permissions of the file it replaces.
	// Keep them when the source has none (Windows), so scripts stay executable.
	if oldErr == nil && src.IsWindows() && !dst.IsWindows() {
		_ = dst.Chmod(tmp, old.Mode.Perm())
	}
	if check != nil {
		if err := check(); err != nil {
			_ = dst.Remove(tmp)
			return err
		}
	}
	err := dst.Rename(tmp, dp)
	if err != nil && oldErr == nil {
		// servers without posix-rename refuse to replace a file
		if rerr := dst.Remove(dp); rerr == nil {
			err = dst.Rename(tmp, dp)
		}
	}
	if err != nil {
		_ = dst.Remove(tmp)
	}
	return err
}

// record stores the new state of an item in the baseline.
func (p Pair) record(it Item, base *Baseline) {
	switch it.Action {
	case DeleteLeft, DeleteRight:
		delete(base.Files, it.Key)
		return
	case RenameRight, RenameLeft:
		// The old name is forgotten when it is gone. When the content
		// differed, it was copied instead and the old file is still there.
		if p.Renamed(it) {
			delete(base.Files, it.FromKey)
		}
	}
	_, _, lp, rp := p.paths(it)
	le, err1 := p.Left.Stat(lp)
	re, err2 := p.Right.Stat(rp)
	if err1 != nil || err2 != nil {
		delete(base.Files, it.Key)
		return
	}
	base.Files[it.Key] = BaseEntry{
		L: Info{Size: le.Size, MTime: le.ModTime.Unix()},
		R: Info{Size: re.Size, MTime: re.ModTime.Unix()},
	}
}

// ConflictName turns "data/x.csv" into "data/x.conflict-20261104-153000.csv".
func ConflictName(rel string, t time.Time) string {
	dir, name := path.Split(rel)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	return dir + strings.TrimSuffix(name, ext) + ".conflict-" + t.Format("20060102-150405") + ext
}

// Backup keeps copies of overwritten and deleted files in a local directory,
// one subdirectory per sync run.
type Backup struct {
	Dir string
}

func NewBackup(root string, t time.Time) *Backup {
	return &Backup{Dir: filepath.Join(root, t.Format("20060102-150405"))}
}

// Save copies p from f to <Dir>/<side>/<rel>.
func (b *Backup) Save(ctx context.Context, f fsys.FS, p, side, rel string) error {
	dst := filepath.Join(b.Dir, side, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_, err := transfer.CopyFile(ctx, f, fsys.NewLocal(), p, dst, nil)
	return err
}

// PruneBackups keeps the newest keep run directories below root.
func PruneBackups(root string, keep int) error {
	des, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var runs []string
	for _, de := range des {
		if de.IsDir() && isRunName(de.Name()) {
			runs = append(runs, de.Name())
		}
	}
	sort.Strings(runs) // names are timestamps
	for len(runs) > keep {
		if err := os.RemoveAll(filepath.Join(root, runs[0])); err != nil {
			return err
		}
		runs = runs[1:]
	}
	return nil
}

// isRunName reports whether name looks like a NewBackup directory
// ("20261104-153000"). Other directories, such as the backups of automatic
// links, are not pruned as runs.
func isRunName(name string) bool {
	if len(name) != len("20060102-150405") {
		return false
	}
	for i, c := range name {
		if i == 8 {
			if c != '-' {
				return false
			}
		} else if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
