// Package syncer compares two directory trees and applies chosen changes.
//
// Safety rules:
//   - Comparing never writes to either side.
//   - Which side changed is decided against the baseline, the state of both
//     sides after the last sync, not by "newer timestamp wins".
//   - Before a file is overwritten or deleted, it is copied to a local backup.
//   - Right before each write the target is checked again. If it changed
//     since the comparison, that item is skipped with an error.
package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Info is the state of one file on one side.
type Info struct {
	Size  int64 `json:"s"`
	MTime int64 `json:"m"` // Unix seconds, SFTP has no finer resolution
}

func same(a, b Info) bool { return a.Size == b.Size && a.MTime == b.MTime }

// BaseEntry is the state of a file on both sides after the last sync.
type BaseEntry struct {
	L Info `json:"l"`
	R Info `json:"r"`
}

// Baseline is stored per (host, left root, right root).
type Baseline struct {
	Host  string               `json:"host"`
	Left  string               `json:"left"`
	Right string               `json:"right"`
	Files map[string]BaseEntry `json:"files"` // key: Pair.key(rel)
	// Heads is git's HEAD of the left and the right side at the last
	// automatic sync, so a branch change while ferry was closed is noticed.
	Heads [2]string `json:"heads,omitempty"`

	path string
}

// OpenBaseline loads the baseline of p. Manual comparisons and automatic
// links use it, so both share the state of a directory pair.
func OpenBaseline(dir, host string, p Pair) (*Baseline, error) {
	left := p.Left.Clean(p.LeftRoot)
	if p.Left.IsWindows() {
		left = strings.ToLower(left)
	}
	return LoadBaseline(dir, host, left, p.Right.Clean(p.RightRoot))
}

// LockPath is a file next to the baseline that a process locks while it
// syncs the pair automatically.
func (b *Baseline) LockPath() string { return strings.TrimSuffix(b.path, ".json") + ".lock" }

// LoadBaseline reads the baseline for a directory pair from dir. A missing
// file yields an empty baseline.
func LoadBaseline(dir, host, left, right string) (*Baseline, error) {
	sum := sha256.Sum256([]byte(host + "\x00" + left + "\x00" + right))
	b := &Baseline{
		Host: host, Left: left, Right: right,
		Files: map[string]BaseEntry{},
		path:  filepath.Join(dir, hex.EncodeToString(sum[:8])+".json"),
	}
	data, err := os.ReadFile(b.path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, b); err != nil {
		return nil, err
	}
	if b.Files == nil {
		b.Files = map[string]BaseEntry{}
	}
	return b, nil
}

// Save writes the baseline atomically.
func (b *Baseline) Save() error {
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, b.path)
}
