package autosync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/fsys"
)

func (e *env) setHead(branch string) {
	e.t.Helper()
	os.MkdirAll(filepath.Join(e.local, ".git"), 0o755)
	if err := os.WriteFile(filepath.Join(e.local, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) idle(en *Engine) {
	e.t.Helper()
	e.eventually("idle", func() bool {
		s := e.state(en)
		return s.Phase == Idle && s.Waiting == 0 && !s.LastSync.IsZero()
	})
}

// More than ConfirmOver overwrites on one side wait for Approve.
func TestManyOverwritesWaitForOK(t *testing.T) {
	e := newEnv(t)
	e.opts.ConfirmOver = 2
	en := e.engine(e.link(Both, false))
	e.idle(en)
	e.eventually("download", func() bool { return e.readLocal("run.sh") != "<missing>" })

	for _, f := range []string{"run.sh", "model.py", "README.md"} {
		e.writeLocal(f, "local rewrite of "+f+", long enough to differ in size\n")
	}
	e.eventually("waits for OK", func() bool { return e.state(en).Phase == NeedsOK })
	s := e.state(en)
	if s.Pending.OverwriteServer != 3 || !strings.Contains(s.Reason, "3 server files") {
		t.Errorf("pending %+v reason %q", s.Pending, s.Reason)
	}
	time.Sleep(200 * time.Millisecond)
	if strings.HasPrefix(e.readRemote("run.sh"), "local rewrite") {
		t.Fatal("uploaded without OK")
	}

	en.Approve("p")
	e.eventually("upload after OK", func() bool {
		return strings.HasPrefix(e.readRemote("run.sh"), "local rewrite") &&
			strings.HasPrefix(e.readRemote("README.md"), "local rewrite")
	})
	e.idle(en)
}

// While git works (index.lock) the link waits. After a branch change it
// copies nothing until Approve. A change while ferry was closed is noticed
// at the next start.
func TestBranchChangeWaitsForOK(t *testing.T) {
	e := newEnv(t)
	e.setHead("main")
	e.writeLocal("a.txt", "main version")
	en := e.engine(e.link(Up, false))
	e.eventually("first upload", func() bool { return e.readRemote("a.txt") == "main version" })
	e.idle(en)

	// git is busy: nothing is copied
	lock := filepath.Join(e.local, ".git", "index.lock")
	os.WriteFile(lock, nil, 0o644)
	e.writeLocal("a.txt", "half checked out")
	e.eventually("git busy", func() bool { return e.state(en).Phase == GitBusy })
	time.Sleep(200 * time.Millisecond)
	if e.readRemote("a.txt") != "main version" {
		t.Fatal("uploaded while git was busy")
	}

	// the checkout ends on another branch: the link waits for an OK
	e.setHead("feature")
	e.writeLocal("a.txt", "feature version")
	os.Remove(lock)
	e.eventually("waits for OK", func() bool { return e.state(en).Phase == NeedsOK })
	if r := e.state(en).Reason; !strings.Contains(r, "main → feature") {
		t.Errorf("reason %q", r)
	}
	time.Sleep(200 * time.Millisecond)
	if e.readRemote("a.txt") != "main version" {
		t.Fatal("uploaded the other branch without OK")
	}
	en.Approve("p")
	e.eventually("upload after OK", func() bool { return e.readRemote("a.txt") == "feature version" })
	e.idle(en)

	// later changes on the same branch sync without asking
	e.writeLocal("a.txt", "feature, second edit")
	e.eventually("normal upload", func() bool { return e.readRemote("a.txt") == "feature, second edit" })
	e.idle(en)

	// branch change while ferry is closed
	en.Close()
	e.setHead("main")
	e.writeLocal("a.txt", "back on main")
	en2 := e.engine(e.link(Up, false))
	e.eventually("waits for OK after restart", func() bool { return e.state(en2).Phase == NeedsOK })
	if e.readRemote("a.txt") != "feature, second edit" {
		t.Fatal("uploaded after restart without OK")
	}
}

// .git as a file (git worktree) points to the real git directory.
func TestFindGitDirWorktree(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, "repo", ".git", "worktrees", "wt")
	os.MkdirAll(gitDir, 0o755)
	os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/topic\n"), 0o644)
	wt := filepath.Join(root, "wt")
	os.MkdirAll(filepath.Join(wt, "sub"), 0o755)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../repo/.git/worktrees/wt\n"), 0o644)

	f := fsys.NewLocal()
	d, ok := findGitDir(f, filepath.Join(wt, "sub"))
	if !ok || !strings.EqualFold(d, gitDir) {
		t.Fatalf("git dir %q %v, want %q", d, ok, gitDir)
	}
	head, busy, err := gitHead(f, d)
	if err != nil || busy || branchName(head) != "topic" {
		t.Errorf("head %q busy %v err %v", head, busy, err)
	}
	if _, ok := findGitDir(f, t.TempDir()); ok {
		t.Error("git dir found outside a repository")
	}
}

func TestPreviewReportsGit(t *testing.T) {
	e := newEnv(t)
	e.setHead("main")
	s, err := New(e.opts).Preview(context.Background(), e.link(Both, false))
	if err != nil {
		t.Fatal(err)
	}
	if !s.LocalGit || s.RemoteGit {
		t.Errorf("local git %v, remote git %v", s.LocalGit, s.RemoteGit)
	}
}
