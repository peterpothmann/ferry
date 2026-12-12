// Package autosync keeps linked directory pairs in sync in the background.
//
// A link connects a local and a server directory with a direction:
//
//	up    local → server: the server directory mirrors the local one
//	down  server → local: the local directory mirrors the server one
//	both  changes go both ways, conflicts are reported and left alone
//
// Each cycle runs syncer.Compare against the stored baseline and applies what
// Plan decides, with the safety rules of package syncer: a backup before a
// file is overwritten or deleted, and a re-check of each target right before
// writing. A file is copied only after it looked the same in two cycles in a
// row, so files that a job or an editor is still writing are not copied half
// done.
package autosync

import (
	"fmt"
	"path"
	"strings"
	"time"

	"ferry/internal/syncer"
)

type Direction string

const (
	Up   Direction = "up"   // local → server
	Down Direction = "down" // server → local
	Both Direction = "both"
)

func ParseDirection(s string) (Direction, error) {
	switch d := Direction(strings.ToLower(strings.TrimSpace(s))); d {
	case Up, Down, Both:
		return d, nil
	}
	return "", fmt.Errorf("direction %q: use up, down or both", s)
}

func (d Direction) Arrow() string {
	switch d {
	case Up:
		return "→"
	case Down:
		return "←"
	}
	return "↔"
}

func (d Direction) Text() string {
	switch d {
	case Up:
		return "local → server"
	case Down:
		return "server → local"
	}
	return "both ways"
}

// Issue is a file the link does not handle on its own. The user resolves it
// in the comparison view.
type Issue struct {
	Rel  string
	Text string
}

// Decision is what one cycle does.
type Decision struct {
	Todo   []syncer.Item // Action set
	Issues []Issue
	// Forget lists files that one-way links stop tracking: deleted on the
	// source while deletions are off. The copy on the target stays.
	Forget []syncer.Item
}

// massDeleteMin: deletions are held back when there are more than this many
// and they remove more than half of the files on that side. An unmounted
// drive or an emptied directory must not empty the other side.
const massDeleteMin = 10

// Plan decides the automatic action for every item of a comparison.
func Plan(items []syncer.Item, d Direction, del bool) Decision {
	var dec Decision
	var delL, delR []syncer.Item
	var onL, onR int
	renames, used := findRenames(items, d)
	dec.Todo = append(dec.Todo, renames...)
	for i, it := range items {
		if used[i] {
			if it.L != nil {
				onL++
			}
			if it.R != nil {
				onR++
			}
			continue
		}
		if it.L != nil {
			onL++
		}
		if it.R != nil {
			onR++
		}
		switch it.Status {
		case syncer.Equal:
			continue
		case syncer.Unsyncable:
			dec.Issues = append(dec.Issues, Issue{it.Rel, it.Reason})
			continue
		}
		a, issue, forget := decide(it, d, del)
		switch {
		case a == syncer.DeleteLeft:
			it.Action = a
			delL = append(delL, it)
		case a == syncer.DeleteRight:
			it.Action = a
			delR = append(delR, it)
		case a != syncer.Skip:
			it.Action = a
			dec.Todo = append(dec.Todo, it)
		case forget:
			dec.Forget = append(dec.Forget, it)
		case issue != "":
			dec.Issues = append(dec.Issues, Issue{it.Rel, issue})
		}
	}
	for _, side := range []struct {
		items []syncer.Item
		total int
		where string
	}{{delL, onL, "local"}, {delR, onR, "on the server"}} {
		n := len(side.items)
		if n > massDeleteMin && 2*n > side.total {
			dec.Issues = append(dec.Issues, Issue{"", fmt.Sprintf(
				"%d of %d files would be deleted %s, held back. Check the directories, then delete in the comparison (s)",
				n, side.total, side.where)})
			continue
		}
		dec.Todo = append(dec.Todo, side.items...)
	}
	return dec
}

// findRenames pairs a file that disappeared on the source side with a new
// file there that has the same size and modification time, which is what a
// rename leaves behind. The old file is compared as it was on the source
// side at the last sync (the baseline), not with its copy on the target:
// servers do not always keep the time ferry sets. A pair must be
// unambiguous: if several files fit,
// the one with the same file name is taken (a renamed directory), otherwise
// none. Apply compares the content before it renames.
//
// "up" follows renames on the local side, "down" on the server, "both" on
// either. used marks the items that became part of a rename.
func findRenames(items []syncer.Item, d Direction) (renames []syncer.Item, used map[int]bool) {
	used = map[int]bool{}
	type sig struct {
		size, mtime int64
	}
	pair := func(newStatus, goneStatus syncer.Status, action syncer.Action) {
		news, gone := map[sig][]int{}, map[sig][]int{}
		for i, it := range items {
			switch {
			case it.Status == newStatus && action == syncer.RenameRight && it.L != nil:
				news[sig{it.L.Size, it.L.MTime}] = append(news[sig{it.L.Size, it.L.MTime}], i)
			case it.Status == newStatus && action == syncer.RenameLeft && it.R != nil:
				news[sig{it.R.Size, it.R.MTime}] = append(news[sig{it.R.Size, it.R.MTime}], i)
			case it.Status == goneStatus && action == syncer.RenameRight && it.R != nil && it.Base != nil:
				gone[sig{it.Base.L.Size, it.Base.L.MTime}] = append(gone[sig{it.Base.L.Size, it.Base.L.MTime}], i)
			case it.Status == goneStatus && action == syncer.RenameLeft && it.L != nil && it.Base != nil:
				gone[sig{it.Base.R.Size, it.Base.R.MTime}] = append(gone[sig{it.Base.R.Size, it.Base.R.MTime}], i)
			}
		}
		match := func(n, g int) {
			nw, old := items[n], items[g]
			r := nw
			r.Action, r.FromKey = action, old.Key
			if action == syncer.RenameRight {
				r.R, r.From = old.R, old.RRel
			} else {
				r.L, r.From = old.L, old.LRel
			}
			r.Reason = "renamed from " + old.Rel
			renames = append(renames, r)
			used[n], used[g] = true, true
		}
		for s, ns := range news {
			gs := gone[s]
			if len(ns) == 1 && len(gs) == 1 {
				match(ns[0], gs[0])
				continue
			}
			// several candidates: only pairs with the same file name, and
			// only names that occur once on each side
			byName := func(idx []int) map[string][]int {
				out := map[string][]int{}
				for _, i := range idx {
					out[path.Base(items[i].Rel)] = append(out[path.Base(items[i].Rel)], i)
				}
				return out
			}
			gn := byName(gs)
			for name, n := range byName(ns) {
				if g := gn[name]; len(n) == 1 && len(g) == 1 {
					match(n[0], g[0])
				}
			}
		}
	}
	if d == Up || d == Both {
		pair(syncer.NewLeft, syncer.DeletedLeft, syncer.RenameRight)
	}
	if d == Down || d == Both {
		pair(syncer.NewRight, syncer.DeletedRight, syncer.RenameLeft)
	}
	return renames, used
}

func decide(it syncer.Item, d Direction, del bool) (a syncer.Action, issue string, forget bool) {
	switch d {
	case Up: // the server mirrors the local directory
		switch {
		case it.L != nil:
			return syncer.ToRight, "", false
		case del:
			return syncer.DeleteRight, "", false
		case it.Status == syncer.NewRight:
			return syncer.Skip, "", false // only on the server, never synced
		}
		return syncer.Skip, "", true
	case Down:
		switch {
		case it.R != nil:
			return syncer.ToLeft, "", false
		case del:
			return syncer.DeleteLeft, "", false
		case it.Status == syncer.NewLeft:
			return syncer.Skip, "", false
		}
		return syncer.Skip, "", true
	}
	switch it.Status {
	case syncer.NewLeft, syncer.ChangedLeft:
		return syncer.ToRight, "", false
	case syncer.NewRight, syncer.ChangedRight:
		return syncer.ToLeft, "", false
	case syncer.DeletedLeft:
		if del {
			return syncer.DeleteRight, "", false
		}
		return syncer.Skip, "deleted locally, still on the server (deletions are off)", false
	case syncer.DeletedRight:
		if del {
			return syncer.DeleteLeft, "", false
		}
		return syncer.Skip, "deleted on the server, still local (deletions are off)", false
	}
	return syncer.Skip, "conflict: " + it.Reason, false
}

// Summary describes what the first cycle of a new or changed link will do.
type Summary struct {
	Upload, Download                int // new files on the target side
	RenameServer, RenameLocal       int // files renamed like on the other side
	OverwriteServer, OverwriteLocal int
	DeleteServer, DeleteLocal       int
	Issues                          []Issue
	// LocalGit and RemoteGit report that the side lies in a git repository
	// (only set by Preview).
	LocalGit, RemoteGit bool
}

func Summarize(dec Decision) Summary {
	var s Summary
	for _, it := range dec.Todo {
		switch it.Action {
		case syncer.ToRight:
			if it.R != nil {
				s.OverwriteServer++
			} else {
				s.Upload++
			}
		case syncer.ToLeft:
			if it.L != nil {
				s.OverwriteLocal++
			} else {
				s.Download++
			}
		case syncer.DeleteRight:
			s.DeleteServer++
		case syncer.DeleteLeft:
			s.DeleteLocal++
		case syncer.RenameRight:
			s.RenameServer++
		case syncer.RenameLeft:
			s.RenameLocal++
		}
	}
	s.Issues = dec.Issues
	return s
}

func (s Summary) Empty() bool {
	return s.Upload+s.Download+s.RenameServer+s.RenameLocal+s.OverwriteServer+s.OverwriteLocal+s.DeleteServer+s.DeleteLocal == 0
}

// took formats a duration for the link log: 0.4 s, 12 s, 3 min 5 s.
func took(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%.0f s", d.Seconds())
	}
	d = d.Round(time.Second)
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

// timing is added to the log line of a copied file: its size, how long the
// copy took, and that the old version was copied to the backup first.
func timing(it syncer.Item, d time.Duration) string {
	var size int64
	var backup bool
	switch it.Action {
	case syncer.ToRight:
		if it.L != nil {
			size = it.L.Size
		}
		backup = it.R != nil
	case syncer.ToLeft:
		if it.R != nil {
			size = it.R.Size
		}
		backup = it.L != nil
	default:
		return ""
	}
	s := fmt.Sprintf(" (%s in %s", sizeText(size), took(d))
	if backup {
		s += ", including the backup of the old version"
	}
	return s + ")"
}

func sizeText(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// activity is what State.Copying shows while an item is applied.
func activity(it syncer.Item) string {
	switch it.Action {
	case syncer.ToRight:
		return "uploading " + it.Rel
	case syncer.ToLeft:
		return "downloading " + it.Rel
	case syncer.DeleteRight, syncer.DeleteLeft:
		return "deleting " + it.Rel
	case syncer.RenameRight, syncer.RenameLeft:
		return "renaming " + it.From
	}
	return it.Rel
}

func describe(it syncer.Item) string {
	switch it.Action {
	case syncer.ToRight:
		return "uploaded " + it.Rel
	case syncer.ToLeft:
		return "downloaded " + it.Rel
	case syncer.DeleteRight:
		return "deleted on the server " + it.Rel
	case syncer.DeleteLeft:
		return "deleted locally " + it.Rel
	case syncer.RenameRight:
		return "renamed on the server " + it.From + " → " + it.Rel
	case syncer.RenameLeft:
		return "renamed locally " + it.From + " → " + it.Rel
	}
	return it.Rel
}
