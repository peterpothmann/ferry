package syncer

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"ferry/internal/fsys"
	"ferry/internal/shell"
	"ferry/internal/transfer"
)

// Pair is the directory pair to compare. Left is local, right is remote.
type Pair struct {
	Left, Right         fsys.FS
	LeftRoot, RightRoot string
	RightRunner         shell.Runner // optional: fast listing and hashing on the server
	Ignore              []string     // name patterns, e.g. ".git", "*.pyc"
}

type Status int

const (
	Equal Status = iota
	NewLeft
	NewRight
	ChangedLeft
	ChangedRight
	DeletedLeft  // was on both sides, deleted on the left, right unchanged
	DeletedRight // was on both sides, deleted on the right, left unchanged
	Conflict
	Unsyncable
)

type Action int

const (
	Skip Action = iota
	ToRight
	ToLeft
	DeleteLeft
	DeleteRight
	KeepBoth // keep the right version as name.conflict-<time>.ext, then left → right
	// RenameRight renames the server file From to the name of the new local
	// file, after a rename on the local side. RenameLeft is the same for a
	// rename on the server. Only automatic links plan them, see autosync.
	RenameRight
	RenameLeft
)

// Item is one file in the comparison.
type Item struct {
	Key        string
	Rel        string // display path
	LRel, RRel string // path on each side, "" if missing
	// RLocal is the local name of the server file. It differs from RRel
	// when the server name is not allowed on Windows ("a:b" → "a_b").
	RLocal string
	L, R   *Info
	Status Status
	Reason string
	Action Action
	// Base is the state of both sides after the last sync, nil for a file
	// that was never synced.
	Base *BaseEntry
	// From and FromKey name the old file of a rename: the server path for
	// RenameRight, the local path for RenameLeft. L and R are the new file
	// and the old file on the other side.
	From, FromKey string
}

// Allowed reports whether a can be applied to the item.
func (it Item) Allowed(a Action) bool {
	if a == Skip {
		return true
	}
	if it.Status == Equal || it.Status == Unsyncable {
		return false
	}
	switch a {
	case ToRight:
		return it.L != nil
	case ToLeft:
		return it.R != nil
	case DeleteLeft:
		return it.L != nil && it.R == nil
	case DeleteRight:
		return it.R != nil && it.L == nil
	case KeepBoth:
		return it.L != nil && it.R != nil
	case RenameRight, RenameLeft:
		return it.L != nil && it.R != nil && it.From != ""
	}
	return false
}

func defaultAction(s Status) Action {
	switch s {
	case NewLeft, ChangedLeft:
		return ToRight
	case NewRight, ChangedRight:
		return ToLeft
	case DeletedRight:
		return DeleteLeft
	case DeletedLeft:
		return DeleteRight
	}
	return Skip
}

// Unambiguous reports whether the default action follows from the baseline
// alone. Only those items are applied by "auto". Deletions are excluded, the
// user confirms them in review.
func (s Status) Unambiguous() bool {
	return s == NewLeft || s == NewRight || s == ChangedLeft || s == ChangedRight
}

func (p Pair) caseInsensitive() bool { return p.Left.IsWindows() || p.Right.IsWindows() }

func (p Pair) key(rel string) string {
	if p.caseInsensitive() {
		return strings.ToLower(rel)
	}
	return rel
}

func (p Pair) leftPath(rel string) string {
	return p.Left.JoinParts(p.LeftRoot, strings.Split(rel, "/"))
}

func (p Pair) rightPath(rel string) string {
	return p.Right.JoinParts(p.RightRoot, strings.Split(rel, "/"))
}

// windowsMapping returns, for every server file, the relative path a copy to
// Windows creates: each path component adapted per directory with
// transfer.WindowsNames, the same rule the copy uses.
func windowsMapping(es []entry) map[string]string {
	children := map[string]map[string]bool{} // directory → names in it
	for _, e := range es {
		dir := ""
		for _, part := range strings.Split(e.rel, "/") {
			if children[dir] == nil {
				children[dir] = map[string]bool{}
			}
			children[dir][part] = true
			dir = path.Join(dir, part)
		}
	}
	names := make(map[string]map[string]string, len(children))
	for dir, set := range children {
		list := make([]string, 0, len(set))
		for n := range set {
			list = append(list, n)
		}
		names[dir] = transfer.WindowsNames(list)
	}
	out := make(map[string]string, len(es))
	for _, e := range es {
		dir := ""
		parts := strings.Split(e.rel, "/")
		mapped := make([]string, len(parts))
		for i, part := range parts {
			mapped[i] = names[dir][part]
			dir = path.Join(dir, part)
		}
		out[e.rel] = strings.Join(mapped, "/")
	}
	return out
}

// Compare scans both sides and classifies every file. It does not write to
// either side. It updates base in memory for files that are equal now and
// drops entries for files that are gone on both sides. The caller saves base.
func Compare(ctx context.Context, p Pair, base *Baseline, report func(string)) ([]Item, error) {
	if report == nil {
		report = func(string) {}
	}
	ig := p.ignorer()
	report("scanning local …")
	le, err := walk(ctx, p.Left, p.LeftRoot, ig, func(n int) { report(fmt.Sprintf("scanning local … %d files", n)) })
	if err != nil {
		return nil, fmt.Errorf("local: %w", err)
	}
	report("scanning server …")
	re, err := p.scanRight(ctx, ig, func(n int) { report(fmt.Sprintf("scanning server … %d files", n)) })
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	// Server names that Windows does not accept get the same local name a
	// copy gives them, so "plot:v2?.txt" pairs with "plot_v2_.txt".
	var localName map[string]string
	if p.Left.IsWindows() {
		localName = windowsMapping(re)
	}
	keyRel := func(e entry, right bool) string {
		if right && localName != nil {
			return localName[e.rel]
		}
		return e.rel
	}

	// index maps keys to entries. dup lists all names of keys that occur
	// more than once (only possible with case-insensitive keys).
	index := func(es []entry, right bool) (map[string]entry, map[string][]string) {
		m, dup := map[string]entry{}, map[string][]string{}
		for _, e := range es {
			k := p.key(keyRel(e, right))
			if prev, ok := m[k]; ok {
				if len(dup[k]) == 0 {
					dup[k] = []string{prev.rel}
				}
				dup[k] = append(dup[k], e.rel)
			}
			m[k] = e
		}
		for _, names := range dup {
			sort.Strings(names)
		}
		return m, dup
	}
	L, dupL := index(le, false)
	R, dupR := index(re, true)

	keys := make([]string, 0, len(L)+len(R))
	for k := range L {
		keys = append(keys, k)
	}
	for k := range R {
		if _, ok := L[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	items := make([]Item, 0, len(keys))
	var pending []int // both present, same size, need content comparison
	for _, k := range keys {
		it := Item{Key: k}
		l, hasL := L[k]
		r, hasR := R[k]
		if hasL {
			li := l.info
			it.L, it.LRel = &li, l.rel
		}
		if hasR {
			ri := r.info
			it.R, it.RRel, it.RLocal = &ri, r.rel, keyRel(r, true)
		}
		it.Rel = it.LRel
		if it.Rel == "" {
			it.Rel = it.RLocal
		}
		b, hasBase := base.Files[k]
		if hasBase {
			it.Base = &BaseEntry{L: b.L, R: b.R}
		}

		switch {
		case len(dupL[k]) > 0 || len(dupR[k]) > 0:
			it.Status, it.Reason = Unsyncable, "names differ only in upper/lower case"
			it.Rel = strings.Join(append(dupL[k], dupR[k]...), " | ")
		case hasL && !hasR:
			switch {
			case !hasBase:
				it.Status = NewLeft
			case same(l.info, b.L):
				it.Status, it.Reason = DeletedRight, "deleted on the server"
			default:
				it.Status, it.Reason = Conflict, "changed locally, deleted on the server"
			}
		case hasR && !hasL:
			switch {
			case !hasBase:
				it.Status = NewRight
			case same(r.info, b.R):
				it.Status, it.Reason = DeletedLeft, "deleted locally"
			default:
				it.Status, it.Reason = Conflict, "changed on the server, deleted locally"
			}
		case hasBase:
			cl, cr := !same(l.info, b.L), !same(r.info, b.R)
			switch {
			case !cl && !cr:
				it.Status = Equal
			case cl && !cr:
				it.Status = ChangedLeft
			case !cl && cr:
				it.Status = ChangedRight
			case l.info.Size != r.info.Size:
				it.Status, it.Reason = Conflict, "changed on both sides"
			default:
				it.Status, it.Reason = Conflict, "changed on both sides"
				pending = append(pending, len(items))
			}
		default: // on both sides, no history
			switch {
			case same(l.info, r.info):
				it.Status = Equal
			case l.info.Size != r.info.Size:
				it.Status, it.Reason = Conflict, "different, no sync history yet"
			default:
				it.Status, it.Reason = Conflict, "different, no sync history yet"
				pending = append(pending, len(items))
			}
		}
		items = append(items, it)
	}

	if len(pending) > 0 {
		report(fmt.Sprintf("comparing content of %d files …", len(pending)))
		rels := make([]string, len(pending))
		for i, idx := range pending {
			rels[i] = items[idx].RRel
		}
		rsum, err := p.hashRight(ctx, rels)
		if err != nil {
			return nil, fmt.Errorf("server checksums: %w", err)
		}
		for _, idx := range pending {
			it := &items[idx]
			lsum, err := hashFile(ctx, p.Left, p.leftPath(it.LRel))
			if err != nil {
				return nil, fmt.Errorf("local checksum %s: %w", it.LRel, err)
			}
			if lsum == rsum[it.RRel] {
				it.Status, it.Reason = Equal, ""
			}
		}
	}

	for i := range items {
		it := &items[i]
		it.Action = defaultAction(it.Status)
		if it.RLocal != "" && it.RLocal != it.RRel && it.Status != Unsyncable {
			note := "name on the server: " + it.RRel
			if it.Reason != "" {
				note = it.Reason + " · " + note
			}
			it.Reason = note
		}
		if it.Status == Equal {
			base.Files[it.Key] = BaseEntry{L: *it.L, R: *it.R}
		}
	}
	for k := range base.Files {
		_, hasL := L[k]
		_, hasR := R[k]
		if !hasL && !hasR {
			delete(base.Files, k)
		}
	}
	return items, nil
}
