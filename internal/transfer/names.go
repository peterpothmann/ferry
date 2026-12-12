package transfer

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

var winReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// WindowsSafeName maps a Linux file name to a name Windows accepts.
// Forbidden characters become '_', a trailing dot or space gets a '_'
// appended, and reserved device names (CON, NUL, COM1, ...) get a '_' prefix.
func WindowsSafeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	s := b.String()
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
		s += "_"
	}
	stem := s
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if winReserved[strings.ToUpper(strings.TrimRight(stem, " "))] {
		s = "_" + s
	}
	return s
}

// nextWindowsName adapts name and, if a name that differs only in case is
// already used in the same directory, appends ~2, ~3, … It records the
// result in used (keys in lower case).
func nextWindowsName(used map[string]bool, name string) string {
	safe := WindowsSafeName(name)
	out := safe
	for n := 2; used[strings.ToLower(out)]; n++ {
		out = withSuffix(safe, n)
	}
	used[strings.ToLower(out)] = true
	return out
}

// WindowsNames returns the Windows name of each entry of one directory, as a
// copy to Windows creates them. Names are processed in sorted order, so
// "Data.csv" stays and "data.csv" becomes "data~2.csv".
func WindowsNames(names []string) map[string]string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	used := map[string]bool{}
	out := make(map[string]string, len(sorted))
	for _, n := range sorted {
		out[n] = nextWindowsName(used, n)
	}
	return out
}

// withSuffix turns "data.csv" into "data~2.csv".
func withSuffix(name string, n int) string {
	ext := path.Ext(name)
	if ext == name { // ".bashrc"
		ext = ""
	}
	return fmt.Sprintf("%s~%d%s", strings.TrimSuffix(name, ext), n, ext)
}
