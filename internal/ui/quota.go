package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The footer of the server pane shows your quota for the directory, where
// the server has mmlsquota (GPFS / IBM Storage Scale, common on clusters).
// mmlsquota lists one line per fileset. A fileset is matched to the path by
// name: "work" covers /work/..., "data_lab" /data/lab/..., "ocean"
// /data/ocean/... Without a match the footer shows the free space as
// before.

const (
	quotaEvery = 5 * time.Minute
	quotaCmd   = "mmlsquota"
)

type quotaEntry struct {
	name                string // fileset, or the file system without filesets
	used, soft, hard    int64  // bytes
	files, fsoft, fhard int64
}

type quotaState struct {
	entries []quotaEntry
	at      time.Time // last answer, zero = never
	asking  bool
	off     bool // the server has no mmlsquota, never ask again
}

type quotaMsg struct {
	entries []quotaEntry
	missing bool
	err     error
}

// fetchQuota asks the server again when the last answer is older than
// quotaEvery.
func (m *Model) fetchQuota(i int) tea.Cmd {
	q := &m.quota
	r := m.runners[i]
	if !m.panes[i].fs.IsRemote() || r == nil || q.off || q.asking || time.Since(q.at) < quotaEvery {
		return nil
	}
	q.asking = true
	return func() tea.Msg {
		out, err := runText(r, "/", quotaCmd+" 2>&1")
		if err != nil {
			if strings.Contains(err.Error(), "is not found on the server") {
				return quotaMsg{missing: true}
			}
			return quotaMsg{err: err}
		}
		return quotaMsg{entries: parseMmlsquota(out)}
	}
}

func (m *Model) onQuota(msg quotaMsg) {
	q := &m.quota
	q.asking = false
	q.at = time.Now() // also after an error: ask again only after quotaEvery
	switch {
	case msg.missing:
		q.off = true
	case msg.err == nil:
		q.entries = msg.entries
	}
}

// parseMmlsquota reads the user lines of mmlsquota:
//
//	Filesystem Fileset    type             KB      quota      limit   in_doubt    grace |    files   quota    limit in_doubt    grace  Remarks
//	gpfs1      work       USR      1476938304 107374182400 858993459200          0     none |   174678       0        0        0     none
//
// Without filesets the Fileset column is missing. The grace column may hold
// two words ("7 days"), so the file part is read after the "|".
func parseMmlsquota(out string) []quotaEntry {
	var entries []quotaEntry
	withFileset := true
	for _, l := range strings.Split(out, "\n") {
		blocks, files, ok := strings.Cut(l, "|")
		f := strings.Fields(blocks)
		if len(f) > 0 && f[0] == "Filesystem" {
			withFileset = len(f) > 1 && f[1] == "Fileset"
			continue
		}
		if !ok {
			continue
		}
		name, rest := "", f
		switch {
		case withFileset && len(f) >= 6:
			name, rest = f[1], f[2:]
		case !withFileset && len(f) >= 5:
			name, rest = f[0], f[1:]
		default:
			continue
		}
		if rest[0] != "USR" {
			continue
		}
		kb := func(s string) int64 {
			n, _ := strconv.ParseInt(s, 10, 64)
			return n * 1024
		}
		e := quotaEntry{name: name, used: kb(rest[1]), soft: kb(rest[2]), hard: kb(rest[3])}
		if ff := strings.Fields(files); len(ff) >= 3 {
			e.files, _ = strconv.ParseInt(ff[0], 10, 64)
			e.fsoft, _ = strconv.ParseInt(ff[1], 10, 64)
			e.fhard, _ = strconv.ParseInt(ff[2], 10, 64)
		}
		entries = append(entries, e)
	}
	return entries
}

// quotaFor finds the entry whose name matches the deepest part of dir: one
// directory name ("work" for /work, "ocean" for /data/ocean) or the
// names up to it joined with "_" ("data_lab" for /data/lab).
func quotaFor(entries []quotaEntry, dir string) (quotaEntry, bool) {
	var parts []string
	for _, p := range strings.Split(dir, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	best, depth := quotaEntry{}, 0
	for _, e := range entries {
		for k := len(parts); k > depth; k-- {
			if e.name == parts[k-1] || e.name == strings.Join(parts[:k], "_") {
				best, depth = e, k
				break
			}
		}
	}
	return best, depth > 0
}

// quotaText is the footer text, "" when no quota applies to dir. It shows
// the limit that is used up more, space or number of files, so the text fits
// next to the entry count. full reports 90 % or more.
func (m *Model) quotaText(dir string) (text string, full bool) {
	e, ok := quotaFor(m.quota.entries, dir)
	if !ok {
		return "", false
	}
	limit, flimit := e.soft, e.fsoft
	if limit == 0 {
		limit = e.hard
	}
	if flimit == 0 {
		flimit = e.fhard
	}
	share := func(used, limit int64) float64 {
		if limit <= 0 {
			return -1
		}
		return float64(used) / float64(limit)
	}
	space, files := share(e.used, limit), share(e.files, flimit)
	switch {
	case space < 0 && files < 0:
		return "", false // no limit on this fileset
	case space >= files:
		return fmt.Sprintf("quota %s of %s", humanSize(e.used), humanSize(limit)), space >= 0.9
	}
	return fmt.Sprintf("quota %s of %s files", shortCount(e.files), shortCount(flimit)), files >= 0.9
}

// shortCount writes 145480 as 145k and 5242880 as 5.2M.
func shortCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + "M"
	case n >= 10_000:
		return strconv.FormatInt(n/1000, 10) + "k"
	}
	return strconv.FormatInt(n, 10)
}
