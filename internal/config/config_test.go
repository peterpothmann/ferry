package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAppDirTakesOverOldName(t *testing.T) {
	base := t.TempDir()
	old := filepath.Join(base, "goscp")
	os.MkdirAll(filepath.Join(old, "sync"), 0o755)
	os.WriteFile(filepath.Join(old, "config.toml"), []byte(`show_hidden = true`), 0o644)

	dir := appDir(base)
	if dir != filepath.Join(base, "ferry") {
		t.Fatalf("dir = %s", dir)
	}
	c, err := LoadFile(filepath.Join(dir, "config.toml"))
	if err != nil || !c.ShowHidden {
		t.Fatalf("config not carried over: %+v %v", c, err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("old directory still there")
	}
	// later starts use the new directory, even if an old one appears again
	os.MkdirAll(old, 0o755)
	if appDir(base) != dir {
		t.Error("second call moved again")
	}
}

func TestAppDirFresh(t *testing.T) {
	base := t.TempDir()
	if got := appDir(base); got != filepath.Join(base, "ferry") {
		t.Errorf("dir = %s", got)
	}
}
