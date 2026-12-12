package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ferry/internal/syncer"
)

func (s *syncView) find(t *testing.T, rel string) (int, syncer.Item) {
	t.Helper()
	for vi, i := range s.visible {
		if s.items[i].Rel == rel {
			return vi, s.items[i]
		}
	}
	t.Fatalf("%s not in sync list", rel)
	return 0, syncer.Item{}
}

func TestSyncReviewApplyAndDiff(t *testing.T) {
	m, local := setup(t)
	press(t, m, "s")
	if m.mode != modeSync || m.syncv == nil || !m.syncv.compared {
		t.Fatalf("mode %v, sync %+v", m.mode, m.syncv)
	}
	_, it := m.syncv.find(t, "run.sh")
	if it.Status != syncer.NewRight || it.Action != syncer.ToLeft {
		t.Fatalf("run.sh = %+v", it)
	}
	view := m.View()
	if !strings.Contains(view, "new server") || !strings.Contains(view, "Compare") {
		t.Errorf("view:\n%s", view)
	}

	// skip README.md, apply the rest
	vi, _ := m.syncv.find(t, "README.md")
	m.syncv.cursor = vi
	press(t, m, "space")
	press(t, m, "a")
	if m.mode != modeConfirm || !strings.Contains(m.confirmText, "← local") {
		t.Fatalf("no confirmation: mode %v %q", m.mode, m.confirmText)
	}
	press(t, m, "y")
	if m.mode != modeSync {
		t.Fatalf("mode after apply = %v, status %q", m.mode, m.status)
	}
	if _, err := os.Stat(filepath.Join(local, "run.sh")); err != nil {
		t.Fatalf("run.sh not synced: %v (status %q)", err, m.status)
	}
	if _, err := os.Stat(filepath.Join(local, "README.md")); err == nil {
		t.Error("skipped file was copied")
	}
	if _, it := m.syncv.find(t, "README.md"); it.Status != syncer.NewRight {
		t.Errorf("README.md after rescan: %+v", it)
	}

	// change locally, then look at the diff
	p := filepath.Join(local, "run.sh")
	if err := os.WriteFile(p, []byte("#!/bin/bash\necho local version\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	os.Chtimes(p, future, future)
	press(t, m, "r")
	vi, it = m.syncv.find(t, "run.sh")
	if it.Status != syncer.ChangedLeft {
		t.Fatalf("run.sh after local edit: %+v", it)
	}
	m.syncv.cursor = vi
	press(t, m, "d")
	if m.viewer == nil || m.viewer.err != nil {
		t.Fatalf("diff viewer: %+v", m.viewer)
	}
	plain := strings.Join(m.viewer.doc.Plain, "\n")
	if !strings.Contains(plain, "-echo local version") || !strings.Contains(plain, "+srun python") {
		t.Errorf("diff:\n%s", plain)
	}
	press(t, m, "esc") // back to the sync view
	if m.mode != modeSync {
		t.Errorf("mode after closing diff = %v", m.mode)
	}
	press(t, m, "esc")
	if m.mode != modeNormal || m.syncv != nil {
		t.Errorf("sync view did not close")
	}
}

func TestSyncDeletionNeedsDecision(t *testing.T) {
	m, local := setup(t)
	press(t, m, "s", "A", "y") // download everything unambiguous
	if _, err := os.Stat(filepath.Join(local, "model.py")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(local, "model.py")); err != nil {
		t.Fatal(err)
	}
	press(t, m, "r")
	_, it := m.syncv.find(t, "model.py")
	if it.Status != syncer.DeletedLeft || it.Action != syncer.DeleteRight {
		t.Fatalf("model.py = %+v", it)
	}
	// "A" leaves deletions alone
	press(t, m, "A")
	if m.mode == modeConfirm {
		press(t, m, "y")
	}
	if _, err := m.panes[1].fs.Stat(m.syncv.pair.RightRoot + "/model.py"); err != nil {
		t.Fatal("auto apply deleted a file on the server")
	}
	// "a" applies it after confirmation, with a backup
	press(t, m, "a")
	if !strings.Contains(m.confirmText, "1 deletion") {
		t.Errorf("confirm text = %q", m.confirmText)
	}
	press(t, m, "y")
	if _, err := m.panes[1].fs.Stat(m.syncv.pair.RightRoot + "/model.py"); err == nil {
		t.Error("model.py still on the server")
	}
	matches, _ := filepath.Glob(filepath.Join(m.cfg.BackupRoot(), "*", "server", "model.py"))
	if len(matches) != 1 {
		t.Errorf("backup of deleted server file: %v", matches)
	}
}
