package fsys

import (
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestRemoteRel(t *testing.T) {
	r := &Remote{}
	cases := []struct {
		base, target string
		parts        []string
		ok           bool
	}{
		{"/work/p", "/work/p", nil, true},
		{"/work/p", "/work/p/a/b", []string{"a", "b"}, true},
		{"/work/p", "/work/proj", nil, false},
		{"/", "/etc", []string{"etc"}, true},
	}
	for _, c := range cases {
		parts, ok := r.Rel(c.base, c.target)
		if ok != c.ok || !reflect.DeepEqual(parts, c.parts) {
			t.Errorf("Rel(%q,%q) = %v,%v", c.base, c.target, parts, ok)
		}
	}
}

// A local subdirectory must map to a remote path with / only.
func TestLocalToRemoteMapping(t *testing.T) {
	l, r := Local{}, &Remote{}
	base := filepath.Join(t.TempDir(), "Project")
	parts, ok := l.Rel(base, filepath.Join(base, "data", "2026"))
	if !ok {
		t.Fatal("not inside")
	}
	if got := r.JoinParts("/work/demo/project", parts); got != "/work/demo/project/data/2026" {
		t.Errorf("got %q", got)
	}
	if runtime.GOOS == "windows" { // Windows paths compare case-insensitively
		if _, ok := l.Rel(base, filepath.Join(filepath.Dir(base), "PROJECT", "x")); !ok {
			t.Error("case-insensitive Rel failed")
		}
	}
}
