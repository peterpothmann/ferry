package autosync

import (
	"fmt"
	"io"
	"strings"

	"ferry/internal/fsys"
)

// A link that syncs a git working tree must not run while git rewrites it
// (checkout, merge, rebase), and must not upload a whole other branch
// without asking. The worker therefore watches the git directory of each
// side: while git works, the link waits. When HEAD changes, the next sync
// waits for the user's OK.

// findGitDir returns the git directory of the repository that contains
// root, searching root and its parents. In a worktree, .git is a file that
// points to the git directory ("gitdir: …/.git/worktrees/name").
func findGitDir(f fsys.FS, root string) (string, bool) {
	p := root
	for range 64 {
		cand := f.Join(p, ".git")
		if e, err := f.Stat(cand); err == nil {
			if e.IsDir {
				return cand, true
			}
			text, err := readSmall(f, cand)
			if err == nil && strings.HasPrefix(text, "gitdir:") {
				dir := strings.TrimSpace(strings.TrimPrefix(text, "gitdir:"))
				if !f.IsAbs(dir) {
					dir = f.Join(p, dir)
				}
				return f.Clean(dir), true
			}
		}
		parent := f.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return "", false
}

// gitBusyMarkers exist while git changes the working tree.
var gitBusyMarkers = []string{"index.lock", "rebase-merge", "rebase-apply"}

// gitHead reads HEAD ("ref: refs/heads/main" or a commit) and reports whether
// git is working right now.
func gitHead(f fsys.FS, gitDir string) (head string, busy bool, err error) {
	for _, m := range gitBusyMarkers {
		if _, err := f.Stat(f.Join(gitDir, m)); err == nil {
			return "", true, nil
		}
	}
	head, err = readSmall(f, f.Join(gitDir, "HEAD"))
	return strings.TrimSpace(head), false, err
}

// branchName shortens HEAD for messages: "main", or the first 8 characters
// of a detached commit.
func branchName(head string) string {
	if r, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		return r
	}
	if len(head) > 8 {
		return head[:8]
	}
	return head
}

func readSmall(f fsys.FS, p string) (string, error) {
	r, err := f.Open(p)
	if err != nil {
		return "", err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 4096))
	return string(b), err
}

// ---- worker ------------------------------------------------------------------

func (w *worker) sides() [2]fsys.FS { return [2]fsys.FS{w.pair.Left, w.pair.Right} }

// findGit looks for the git directories of both sides once, when the link
// starts. saved is HEAD at the last sync: if it differs now, the branch
// changed while ferry was closed, and the first sync asks.
func (w *worker) findGit(saved [2]string) {
	roots := [2]string{w.pair.LeftRoot, w.pair.RightRoot}
	for i, f := range w.sides() {
		if d, ok := findGitDir(f, roots[i]); ok {
			w.gitDir[i] = d
			w.head[i] = saved[i]
			if w.head[i] == "" {
				w.head[i], _, _ = gitHead(f, d)
			}
		}
	}
}

// gitBusy reports a running git command on either side. It also notices a
// branch change since the last check and remembers it in w.switched.
func (w *worker) gitBusy() bool {
	where := [2]string{"local", "on the server"}
	for i, f := range w.sides() {
		if w.gitDir[i] == "" {
			continue
		}
		head, busy, err := gitHead(f, w.gitDir[i])
		if busy {
			return true
		}
		if err != nil || head == "" {
			continue
		}
		if w.head[i] != "" && head != w.head[i] {
			w.switched = fmt.Sprintf("branch changed %s: %s → %s", where[i], branchName(w.head[i]), branchName(head))
			w.emit(Event{Text: w.switched + ", the next sync waits for your OK"})
		}
		w.head[i] = head
	}
	return false
}

// needsOK reports that the planned sync must wait for Approve: after a
// branch change, or when it would overwrite many files on one side.
func (w *worker) needsOK(sum Summary) bool {
	if sum.Empty() {
		return false
	}
	o := w.e.o
	reason := w.switched
	if reason == "" {
		switch {
		case sum.OverwriteServer > o.ConfirmOver:
			reason = fmt.Sprintf("%d server files would be overwritten (more than %d)", sum.OverwriteServer, o.ConfirmOver)
		case sum.OverwriteLocal > o.ConfirmOver:
			reason = fmt.Sprintf("%d local files would be overwritten (more than %d)", sum.OverwriteLocal, o.ConfirmOver)
		}
	}
	if reason == "" {
		return false
	}
	w.mu.Lock()
	ok := w.approved != nil && covers(*w.approved, sum)
	w.mu.Unlock()
	if ok {
		return false
	}
	w.update(func(s *State) {
		s.Phase, s.Err, s.Pending, s.Reason = NeedsOK, "", sum, reason
	})
	w.emitOnce(reason+", waiting for your OK", false, w.reported)
	return true
}

// covers reports that sum overwrites and deletes no more files than the
// approved summary announced. New files destroy nothing and do not count.
func covers(ok, sum Summary) bool {
	return sum.OverwriteServer <= ok.OverwriteServer && sum.OverwriteLocal <= ok.OverwriteLocal &&
		sum.DeleteServer <= ok.DeleteServer && sum.DeleteLocal <= ok.DeleteLocal
}
