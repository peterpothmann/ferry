// Package config loads and saves ferry's TOML configuration.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// Bookmark marks a local directory, a remote directory, or both. A bookmark
// with both sides is a project pair: jumping to it moves both panes, and "="
// mirrors the current subdirectory to the other side.
type Bookmark struct {
	Name string `toml:"name"`
	Key  string `toml:"key,omitempty"` // quick-jump key, e.g. "1"
	// Host is the SSH host alias, empty = every host. LocalHost marks a
	// bookmark of the local mode, where both sides are local directories.
	Host   string `toml:"host,omitempty"`
	Local  string `toml:"local,omitempty"`
	Remote string `toml:"remote,omitempty"`
}

// Link keeps a local and a server directory in sync automatically while
// ferry runs (or "ferry watch"). Direction is "up" (local → server, the
// server mirrors the local directory), "down" (server → local) or "both".
type Link struct {
	Name      string `toml:"name"`
	Host      string `toml:"host,omitempty"` // SSH host alias, empty = every host
	Local     string `toml:"local"`
	Remote    string `toml:"remote"`
	Direction string `toml:"direction"`
	// Delete propagates deletions. Off: a file deleted on one side stays on
	// the other side.
	Delete bool `toml:"delete"`
	Paused bool `toml:"paused,omitempty"`
}

// LocalHost is the host name of the local mode ("ferry" without a host).
// Its bookmarks hold a local directory on both sides.
const LocalHost = "local"

type Config struct {
	ShowHidden bool `toml:"show_hidden"`
	// Sort is the order of all directories: name, size, date or ext, a
	// leading "-" reverses it ("-date" = oldest first). u changes it.
	Sort string `toml:"sort"`
	// DirSort holds the directories with their own order, the key is
	// DirSortKey, e.g. "cluster:/work/x" or "local:C:\data".
	DirSort map[string]string `toml:"dir_sort,omitempty"`
	// Theme is "dark" or "light", Colors changes single colors of it.
	Theme  string            `toml:"theme,omitempty"`
	Colors map[string]string `toml:"colors,omitempty"`
	// TrashDays is how old a delete in the server trash may get before ferry
	// empties it at the start, 0 = never. TrashDirs gives a host the trash
	// directory to try first, e.g. cluster = "/work/me/.ferry-trash".
	TrashDays int               `toml:"trash_days"`
	TrashDirs map[string]string `toml:"trash_dirs,omitempty"`
	// Keys gives actions of the file panes other keys: sort = "s".
	Keys map[string]string `toml:"keys,omitempty"`
	// ServerShellTmux runs server shells in tmux (if the server has it), so
	// Ctrl+k can keep them and they survive a break of the connection.
	ServerShellTmux bool `toml:"server_shell_tmux"`
	// KeptShellIdleMinutes ends a kept server shell (Ctrl+k) that waited
	// this long at its prompt, no program running in it, while no ferry was
	// attached. 0 = never.
	KeptShellIdleMinutes int `toml:"kept_shell_idle_minutes"`
	// ShellKeys are the keys inside a shell: back to ferry, next and previous
	// shell, new shell. back = "ctrl+q".
	ShellKeys      map[string]string `toml:"shell_keys,omitempty"`
	ViewerMaxBytes int64             `toml:"viewer_max_bytes"`
	ViewerStyle    string            `toml:"viewer_style"` // chroma style name
	// Wrap breaks long lines in the viewer and the editor onto the next
	// rows instead of cutting them at the right edge. w or Alt+z switches.
	Wrap bool `toml:"wrap"`
	// LocalShell is the command prefix for ":" on the local side, the command
	// line is appended, e.g. ["sh", "-c"]. Empty = PowerShell on Windows.
	LocalShell []string `toml:"local_shell,omitempty"`
	// RemoteShell wraps ":" commands on the server: RemoteShell 'cd DIR && CMD'.
	// "bash -lc" loads the login profile (module command). "" = no wrapper.
	RemoteShell string `toml:"remote_shell"`
	// SyncIgnore lists name patterns the comparison skips on both sides.
	SyncIgnore []string `toml:"sync_ignore"`
	// SyncBackups is the number of sync runs whose backups are kept.
	SyncBackups int `toml:"sync_backups"`
	// BackupDir holds copies of files a sync overwrote or deleted.
	// Empty = <UserCacheDir>/ferry/backup (%LocalAppData% on Windows).
	BackupDir string `toml:"backup_dir,omitempty"`
	// Editor is the command for "o", the file path is appended, e.g.
	// ["code"] or ["notepad++.exe"]. Empty = VS Code if installed, else Notepad.
	Editor []string `toml:"editor,omitempty"`
	// WatchLocalSeconds is how often links check the local directory,
	// WatchRemoteSeconds how often they scan the server directory.
	WatchLocalSeconds  int `toml:"watch_local_seconds"`
	WatchRemoteSeconds int `toml:"watch_remote_seconds"`
	// WatchSettleSeconds is how long a changed file must stay as it is before
	// a link copies it, so files that are still being written are left alone.
	WatchSettleSeconds int `toml:"watch_settle_seconds"`
	// AutoRefresh lets the file panes follow their directories. The two
	// numbers are how often a local and a server directory are read again.
	AutoRefresh          bool `toml:"auto_refresh"`
	RefreshLocalSeconds  int  `toml:"refresh_local_seconds"`
	RefreshRemoteSeconds int  `toml:"refresh_remote_seconds"`
	// SyncConfirmOver is how many files a link may overwrite on one side
	// in one sync without asking.
	SyncConfirmOver int        `toml:"sync_confirm_over"`
	Bookmarks       []Bookmark `toml:"bookmarks"`
	Links           []Link     `toml:"links"`

	path    string
	unknown []string // names in the file that ferry does not know
}

const defaultViewerMax = 4 << 20

func Default() *Config {
	return &Config{
		ViewerMaxBytes:       defaultViewerMax,
		ViewerStyle:          "monokai",
		Sort:                 "name",
		TrashDays:            7,
		KeptShellIdleMinutes: 5,
		ServerShellTmux:      true,
		RemoteShell:          "bash -lc",
		SyncIgnore: []string{".git", ".svn", ".hg", "__pycache__", "*.pyc", ".ipynb_checkpoints",
			".Rproj.user", ".DS_Store", "Thumbs.db", "desktop.ini", "*.swp", "~$*"},
		SyncBackups:        20,
		WatchLocalSeconds:  2,
		WatchRemoteSeconds: 30,
		WatchSettleSeconds: 3,
		SyncConfirmOver:    20,

		AutoRefresh:          true,
		RefreshLocalSeconds:  1,
		RefreshRemoteSeconds: 3,
	}
}

// SyncStateDir holds the baselines of directory pairs, next to the config file.
func (c *Config) SyncStateDir() string {
	return filepath.Join(filepath.Dir(c.path), "sync")
}

// BackupRoot returns BackupDir or the default in the user cache directory.
func (c *Config) BackupRoot() string {
	if c.BackupDir != "" {
		return c.BackupDir
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(appDir(d), "backup")
	}
	return filepath.Join(filepath.Dir(c.path), "backup")
}

// Path returns $FERRY_CONFIG or <UserConfigDir>/ferry/config.toml
// (%AppData%\ferry\config.toml on Windows).
func Path() (string, error) {
	for _, env := range []string{"FERRY_CONFIG", "GOSCP_CONFIG"} { // GOSCP_: name until 2026-11
		if p := os.Getenv(env); p != "" {
			return p, nil
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(appDir(dir), "config.toml"), nil
}

// appDir returns <base>/ferry. Until November 2026 the program was called
// goscp: if only <base>/goscp exists, it is renamed to <base>/ferry, so
// bookmarks, links, the sync state and backups carry over. If the rename
// fails, for example because a goscp still running holds a file open, the
// old directory stays in use.
func appDir(base string) string {
	dir, old := filepath.Join(base, "ferry"), filepath.Join(base, "goscp")
	if _, err := os.Stat(dir); err == nil {
		return dir
	}
	if _, err := os.Stat(old); err != nil {
		return dir
	}
	if err := os.Rename(old, dir); err != nil {
		return old
	}
	return dir
}

// Load reads the config file. A missing file yields the defaults.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	return LoadFile(p)
}

func LoadFile(p string) (*Config, error) {
	c := Default()
	c.path = p
	md, err := toml.DecodeFile(p, c)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("config %s: %w", p, err)
	}
	for _, k := range md.Undecoded() {
		c.unknown = append(c.unknown, k.String())
	}
	if c.ViewerMaxBytes <= 0 {
		c.ViewerMaxBytes = defaultViewerMax
	}
	if c.ViewerStyle == "" {
		c.ViewerStyle = "monokai"
	}
	if c.SyncBackups <= 0 {
		c.SyncBackups = 20
	}
	if c.WatchLocalSeconds <= 0 {
		c.WatchLocalSeconds = 2
	}
	if c.WatchRemoteSeconds <= 0 {
		c.WatchRemoteSeconds = 30
	}
	if c.WatchSettleSeconds <= 0 {
		c.WatchSettleSeconds = 3
	}
	if c.SyncConfirmOver <= 0 {
		c.SyncConfirmOver = 20
	}
	if c.RefreshLocalSeconds <= 0 {
		c.RefreshLocalSeconds = 1
	}
	if c.RefreshRemoteSeconds <= 0 {
		c.RefreshRemoteSeconds = 3
	}
	return c, nil
}

func (c *Config) FilePath() string { return c.path }

// Unknown lists the names in the file that ferry does not know, mostly
// typing errors such as "them" for "theme".
func (c *Config) Unknown() []string { return c.unknown }

// Save writes the config atomically.
func (c *Config) Save() error {
	if c.path == "" {
		return errors.New("config: no file path")
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := toml.NewEncoder(f).Encode(c); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// DirSortKey is the key of a directory in DirSort.
func DirSortKey(host, dir string) string { return host + ":" + dir }

// SortFor returns the order of directory dir on host and whether the
// directory has its own (DirSort) instead of the one of all directories.
func (c *Config) SortFor(host, dir string) (string, bool) {
	if s, ok := c.DirSort[DirSortKey(host, dir)]; ok {
		return s, true
	}
	return c.Sort, false
}

// BookmarksFor returns the indices of bookmarks that apply to host.
// Bookmarks for every host (empty Host) hold server paths, so the local
// mode gets only its own bookmarks.
func (c *Config) BookmarksFor(host string) []int {
	var out []int
	for i, b := range c.Bookmarks {
		if b.Host == host || (b.Host == "" && host != LocalHost) {
			out = append(out, i)
		}
	}
	return out
}

// ByKey returns the bookmark bound to key for host.
func (c *Config) ByKey(host, key string) (Bookmark, bool) {
	for _, i := range c.BookmarksFor(host) {
		if c.Bookmarks[i].Key == key {
			return c.Bookmarks[i], true
		}
	}
	return Bookmark{}, false
}

// LinksFor returns the links that apply to host.
func (c *Config) LinksFor(host string) []Link {
	var out []Link
	for _, l := range c.Links {
		if l.Host == "" || l.Host == host {
			out = append(out, l)
		}
	}
	return out
}
