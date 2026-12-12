package trash

import (
	"os"
	"path/filepath"
	"testing"
)

// It puts two small files into the real recycle bin, so it runs only with
// FERRY_TEST_RECYCLE=1.
func TestRecycleMovesFilesAway(t *testing.T) {
	if os.Getenv("FERRY_TEST_RECYCLE") != "1" {
		t.Skip("set FERRY_TEST_RECYCLE=1, the test fills the recycle bin")
	}
	dir := t.TempDir()
	if !Available(dir) {
		t.Skip("the temp directory is not on a drive with a recycle bin")
	}
	a := filepath.Join(dir, "ferry-trash-test-a.txt")
	sub := filepath.Join(dir, "ferry-trash-test-dir")
	os.WriteFile(a, []byte("a"), 0o644)
	os.MkdirAll(filepath.Join(sub, "x"), 0o755)
	os.WriteFile(filepath.Join(sub, "x", "b.txt"), []byte("b"), 0o644)
	if err := Recycle([]string{a, sub}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a, sub} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still there: %v", p, err)
		}
	}
}

func TestAvailable(t *testing.T) {
	if Available(`\\server\share\x`) {
		t.Error("UNC path counted as recycle bin")
	}
	if Available("relative") {
		t.Error("path without a drive counted as recycle bin")
	}
}
