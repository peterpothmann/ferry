// Package open starts external programs for a file: a text editor or the
// application the operating system associates with the file type.
package open

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Editor returns the command that edits path. argv is the configured editor
// (e.g. ["code"]). Empty means Notepad on Windows, elsewhere $VISUAL, $EDITOR
// or vi.
//
// terminal reports whether the editor runs inside the terminal (vi, nano)
// and therefore must take over the screen, like the "S" shell.
func Editor(argv []string, path string) (cmd *exec.Cmd, terminal bool) {
	if len(argv) == 0 {
		argv = defaultEditor()
	}
	c := exec.Command(argv[0], append(argv[1:], path)...)
	return c, isTerminalEditor(argv[0])
}

func defaultEditor() []string {
	if runtime.GOOS == "windows" {
		return []string{"notepad.exe"}
	}
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := strings.Fields(os.Getenv(env)); len(v) > 0 {
			return v
		}
	}
	return []string{"vi"}
}

func isTerminalEditor(p string) bool {
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(p)), ".exe") {
	case "vi", "vim", "nvim", "nano", "emacs", "micro", "helix", "hx", "joe", "ne", "kak":
		return true
	}
	return false
}

// executable lists types that the default "open" action would run instead of
// show. ferry opens those in the editor.
var executable = map[string]bool{
	".exe": true, ".com": true, ".bat": true, ".cmd": true, ".ps1": true, ".psm1": true,
	".vbs": true, ".vbe": true, ".js": true, ".jse": true, ".wsf": true, ".wsh": true,
	".msi": true, ".msc": true, ".scr": true, ".lnk": true, ".reg": true, ".jar": true,
	".py": true, ".pyw": true, ".sh": true, ".bash": true, ".pl": true, ".rb": true,
	".r": true, ".jl": true, ".hta": true, ".cpl": true, ".appref-ms": true,
}

// appTypes open in the application Windows associates with them, not in
// the text editor.
var appTypes = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".bmp": true, ".tif": true, ".tiff": true,
	".webp": true, ".svg": true, ".ico": true, ".heic": true, ".eps": true,
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
	".odt": true, ".ods": true, ".odp": true, ".mp4": true, ".mov": true, ".avi": true, ".mkv": true,
	".mp3": true, ".wav": true, ".zip": true, ".7z": true,
}

// PrefersApp reports whether path should open in its default application
// rather than the text editor: images, PDF, Office documents, media, and
// files with binary content. Programs and scripts never do, opening them
// would run them.
func PrefersApp(path string) bool {
	if RunsOnOpen(path) {
		return false
	}
	if appTypes[strings.ToLower(filepath.Ext(path))] {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 8000)
	n, _ := io.ReadFull(f, buf)
	return bytes.IndexByte(buf[:n], 0) >= 0
}

// IsAppType reports whether name is an image, PDF, Office document, media
// file or archive by its extension alone. It reads nothing, so it also works
// for server files.
func IsAppType(name string) bool {
	return appTypes[strings.ToLower(filepath.Ext(name))]
}

// RunsOnOpen reports whether opening name with its default app would
// execute it (scripts, programs, shortcuts).
func RunsOnOpen(name string) bool {
	return executable[strings.ToLower(filepath.Ext(name))]
}

// Default opens path with the application associated with its type. It does
// not wait for the application.
func Default(path string) error { return defaultOpen(path) }

// Explorer shows directory dir in the file manager (Windows Explorer), with
// file given that file selected. It does not wait for the window.
func Explorer(dir, file string) error { return explorer(dir, file) }
