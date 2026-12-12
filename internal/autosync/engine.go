package autosync

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ferry/internal/config"
	"ferry/internal/fsys"
	"ferry/internal/shell"
	"ferry/internal/syncer"
)

var errLocked = errors.New("locked by another ferry process")

// Options configures an Engine. One engine serves the links of one host.
type Options struct {
	Host         string
	Local        fsys.FS
	Remote       fsys.FS
	RemoteRunner shell.Runner // optional: fast listing with find
	StateDir     string       // baselines and locks, shared with the comparison view
	BackupRoot   string       // backups go to <BackupRoot>/auto/<link>/<time>
	Keep         int          // backup runs kept per link
	Ignore       []string
	// LocalInterval is how often the local directory is checked for changes,
	// RemoteInterval how often the server directory is scanned. A change is
	// copied once it looked the same for Settle.
	LocalInterval, RemoteInterval, Settle time.Duration
	// ConfirmOver is how many files a sync may overwrite on one side
	// without asking. 0 means 20.
	ConfirmOver int
	// OnEvent receives log lines. It is called from background goroutines
	// and must not block.
	OnEvent func(Event)
}

// Event is one log line of a link.
type Event struct {
	Time time.Time
	Link string
	Text string
	Err  bool
	// WroteLocal and WroteRemote report that files on that side changed.
	WroteLocal, WroteRemote bool
}

type Phase int

const (
	Starting Phase = iota
	Idle
	Syncing
	Held   // a comparison view is open on the pair
	Locked // another ferry process syncs the pair
	Failed
	Paused
	GitBusy // git changes the working tree right now
	NeedsOK // the next sync waits for Approve, see State.Pending
)

func (p Phase) String() string {
	return [...]string{"starting", "ok", "syncing", "on hold", "other process", "error", "paused",
		"git running", "waits for OK"}[p]
}

// State is a snapshot of one link.
type State struct {
	Link          config.Link
	Dir           Direction
	Local, Remote string // resolved roots
	Phase         Phase
	Err           string
	LastSync      time.Time
	Issues        []Issue
	Waiting       int    // changes waiting until the file stops changing
	Copying       string // "uploading run.sh" while a file is copied, renamed or deleted
	// Pending is what the next sync would do and Reason why it waits for
	// Approve (phase NeedsOK).
	Pending Summary
	Reason  string
}

type Engine struct {
	o      Options
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	workers []*worker

	compares atomic.Int32 // full comparisons so far, for tests
}

func New(o Options) *Engine {
	if o.LocalInterval <= 0 {
		o.LocalInterval = 2 * time.Second
	}
	if o.RemoteInterval <= 0 {
		o.RemoteInterval = 30 * time.Second
	}
	if o.Settle <= 0 {
		o.Settle = 3 * time.Second
	}
	if o.Keep <= 0 {
		o.Keep = 20
	}
	if o.ConfirmOver <= 0 {
		o.ConfirmOver = 20
	}
	if o.OnEvent == nil {
		o.OnEvent = func(Event) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{o: o, ctx: ctx, cancel: cancel}
}

// Set starts, keeps or stops workers so that exactly the given links run.
// A link whose settings changed restarts.
func (e *Engine) Set(links []config.Link) {
	e.mu.Lock()
	defer e.mu.Unlock()
	old := map[string]*worker{}
	for _, w := range e.workers {
		old[w.link.Name] = w
	}
	var keep, start []*worker
	names := map[string]bool{}
	for _, l := range links {
		if w, ok := old[l.Name]; ok && w.link == l && !names[l.Name] {
			keep = append(keep, w)
			delete(old, l.Name)
			names[l.Name] = true
			continue
		}
		w := e.newWorker(l)
		if names[l.Name] {
			w.state.Phase, w.state.Err = Failed, "another link has the same name"
		}
		names[l.Name] = true
		start = append(start, w)
	}
	// Stopped workers release their locks before new ones try to take them.
	var stopped []<-chan struct{}
	for _, w := range old {
		w.cancel()
		stopped = append(stopped, w.done)
	}
	for _, w := range start {
		if w.state.Phase == Starting {
			ctx, cancel := context.WithCancel(e.ctx)
			w.cancel = cancel
			go w.run(ctx, stopped)
		} else {
			close(w.done)
		}
	}
	e.workers = append(keep, start...)
	// keep the order of links
	order := map[string]int{}
	for i, l := range links {
		if _, ok := order[l.Name]; !ok {
			order[l.Name] = i
		}
	}
	ws := e.workers
	for i := 1; i < len(ws); i++ {
		for j := i; j > 0 && order[ws[j].link.Name] < order[ws[j-1].link.Name]; j-- {
			ws[j], ws[j-1] = ws[j-1], ws[j]
		}
	}
}

// States returns a snapshot of all links in the order of Set.
func (e *Engine) States() []State {
	e.mu.Lock()
	ws := append([]*worker(nil), e.workers...)
	e.mu.Unlock()
	out := make([]State, len(ws))
	for i, w := range ws {
		out[i] = w.snapshot()
	}
	return out
}

// SyncNow starts a cycle of the named link right away.
func (e *Engine) SyncNow(name string) {
	if w := e.find(func(w *worker) bool { return w.link.Name == name }); w != nil {
		w.poke()
	}
}

// Approve lets the named link apply what it waits for (phase NeedsOK). The
// OK covers at most the shown number of overwrites and deletions, if the
// change grows the link asks again.
func (e *Engine) Approve(name string) {
	w := e.find(func(w *worker) bool { return w.link.Name == name })
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.state.Phase == NeedsOK {
		p := w.state.Pending
		w.approved = &p
	}
	w.mu.Unlock()
	w.poke()
}

// Hold stops automatic cycles of the link on local ↔ remote, if there is
// one, until release is called. wait blocks until a running cycle has ended.
// The comparison view holds its pair, so both never write at the same time.
func (e *Engine) Hold(local, remote string) (release, wait func()) {
	k := e.pairKey(local, remote)
	w := e.find(func(w *worker) bool { return w.key == k })
	if w == nil {
		return func() {}, func() {}
	}
	w.holds.Add(1)
	var once sync.Once
	return func() {
			once.Do(func() {
				w.holds.Add(-1)
				w.poke()
			})
		}, func() {
			w.cycleMu.Lock()
			w.cycleMu.Unlock() // only waits for a running cycle
		}
}

// Linked returns the state of the link on local ↔ remote.
func (e *Engine) Linked(local, remote string) (State, bool) {
	k := e.pairKey(local, remote)
	if w := e.find(func(w *worker) bool { return w.key == k }); w != nil {
		return w.snapshot(), true
	}
	return State{}, false
}

// Close stops all links and waits until running copies have ended.
func (e *Engine) Close() {
	e.cancel()
	e.mu.Lock()
	ws := e.workers
	e.mu.Unlock()
	for _, w := range ws {
		<-w.done
	}
}

// Preview compares the directories of l and returns what its next cycle
// would do. It writes nothing, not even the baseline.
func (e *Engine) Preview(ctx context.Context, l config.Link) (Summary, error) {
	w := e.newWorker(l)
	if w.state.Phase == Failed {
		return Summary{}, errors.New(w.state.Err)
	}
	base, err := syncer.OpenBaseline(e.o.StateDir, e.o.Host, w.pair)
	if err != nil {
		return Summary{}, err
	}
	items, err := syncer.Compare(ctx, w.pair, base, nil)
	if err != nil {
		return Summary{}, err
	}
	sum := Summarize(Plan(items, w.dir, l.Delete))
	_, sum.LocalGit = findGitDir(w.pair.Left, w.pair.LeftRoot)
	_, sum.RemoteGit = findGitDir(w.pair.Right, w.pair.RightRoot)
	return sum, nil
}

func (e *Engine) find(f func(*worker) bool) *worker {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, w := range e.workers {
		if f(w) {
			return w
		}
	}
	return nil
}

func (e *Engine) pairKey(local, remote string) string {
	local = e.o.Local.Clean(local)
	if e.o.Local.IsWindows() {
		local = strings.ToLower(local)
	}
	return local + "\x00" + e.o.Remote.Clean(remote)
}

// ---- worker ----------------------------------------------------------------

type worker struct {
	e       *Engine
	link    config.Link
	dir     Direction
	pair    syncer.Pair
	key     string
	cancel  context.CancelFunc
	done    chan struct{}
	wake    chan struct{}
	holds   atomic.Int32
	cycleMu sync.Mutex // held during a cycle

	mu    sync.Mutex
	state State

	approved *Summary // guarded by mu, set by Approve

	// owned by run
	seen     map[string]fileState
	plan     *Decision       // changes the last cycle saw but did not apply yet, see cycle
	reported map[string]bool // issue and error texts already logged
	gitDir   [2]string       // git directory of the local and the server side, "" = none
	head     [2]string       // HEAD at the last check
	switched string          // branch change since the last applied sync, waits for an OK
}

// fileState is what a cycle saw of one file. A change is applied when the
// next cycle sees the same.
type fileState struct {
	l, r *syncer.Info
	a    syncer.Action
}

func (f fileState) equal(g fileState) bool {
	eq := func(a, b *syncer.Info) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return f.a == g.a && eq(f.l, g.l) && eq(f.r, g.r)
}

func (e *Engine) newWorker(l config.Link) *worker {
	w := &worker{e: e, link: l, cancel: func() {}, done: make(chan struct{}), wake: make(chan struct{}, 1),
		seen: map[string]fileState{}, reported: map[string]bool{}}
	w.state = State{Link: l, Phase: Starting}
	if l.Paused {
		w.state.Phase = Paused
	}
	fail := func(err error) *worker {
		w.state.Phase, w.state.Err = Failed, err.Error()
		return w
	}
	d, err := ParseDirection(l.Direction)
	if err != nil {
		return fail(err)
	}
	w.dir, w.state.Dir = d, d
	if strings.TrimSpace(l.Name) == "" {
		return fail(errors.New("link without a name"))
	}
	local, err := resolve(e.o.Local, l.Local)
	if err != nil {
		return fail(fmt.Errorf("local directory: %w", err))
	}
	remote, err := resolve(e.o.Remote, l.Remote)
	if err != nil {
		return fail(fmt.Errorf("server directory: %w", err))
	}
	w.state.Local, w.state.Remote = local, remote
	w.pair = syncer.Pair{Left: e.o.Local, Right: e.o.Remote, LeftRoot: local, RightRoot: remote,
		RightRunner: e.o.RemoteRunner, Ignore: e.o.Ignore}
	w.key = e.pairKey(local, remote)
	return w
}

// resolve expands "~" and requires an absolute path.
func resolve(f fsys.FS, p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("missing")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := f.Home()
		if err != nil {
			return "", err
		}
		p = f.Join(home, strings.TrimLeft(p[1:], `/\`))
	}
	if !f.IsAbs(p) {
		return "", fmt.Errorf("%s is not an absolute path", p)
	}
	return f.Clean(p), nil
}

func (w *worker) snapshot() State {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.state
	s.Issues = append([]Issue(nil), s.Issues...)
	return s
}

func (w *worker) update(f func(*State)) {
	w.mu.Lock()
	f(&w.state)
	w.mu.Unlock()
}

func (w *worker) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *worker) emit(ev Event) {
	ev.Time, ev.Link = time.Now(), w.link.Name
	w.e.o.OnEvent(ev)
}

// emitOnce logs text only the first time it occurs in a row of cycles.
func (w *worker) emitOnce(text string, isErr bool, now map[string]bool) {
	now[text] = true
	if !w.reported[text] {
		w.emit(Event{Text: text, Err: isErr})
	}
}

func (w *worker) fail(err error) {
	w.update(func(s *State) { s.Phase, s.Err = Failed, err.Error() })
	if !w.reported[err.Error()] {
		w.reported = map[string]bool{err.Error(): true}
		w.emit(Event{Text: err.Error(), Err: true})
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (w *worker) run(ctx context.Context, after []<-chan struct{}) {
	defer close(w.done)
	o := w.e.o
	for _, ch := range after {
		select {
		case <-ch:
		case <-ctx.Done():
			return
		}
	}
	base, err := syncer.OpenBaseline(o.StateDir, o.Host, w.pair)
	if err != nil {
		w.fail(err)
		return
	}
	var unlock func()
	for {
		unlock, err = tryLock(base.LockPath())
		if err == nil {
			break
		}
		if !errors.Is(err, errLocked) {
			w.fail(fmt.Errorf("lock: %w", err))
			return
		}
		w.update(func(s *State) { s.Phase, s.Err = Locked, "another ferry process syncs this link" })
		if !w.reported["locked"] {
			w.reported["locked"] = true
			w.emit(Event{Text: "another ferry process syncs this link, waiting"})
		}
		if !sleep(ctx, o.RemoteInterval) {
			return
		}
	}
	defer unlock()
	w.reported = map[string]bool{}
	w.findGit(base.Heads)
	w.emit(Event{Text: fmt.Sprintf("watching %s %s %s", w.pair.LeftRoot, w.dir.Arrow(), w.pair.RightRoot)})

	tick := time.NewTicker(o.LocalInterval)
	defer tick.Stop()
	var fp string
	var nextFull, recheck time.Time // zero nextFull: cycle now
	for {
		now := time.Now()
		fullDue := !now.Before(nextFull)
		recheckDue := !recheck.IsZero() && !now.Before(recheck)
		due := fullDue || recheckDue
		// After the settle time the changes of the last comparison are applied
		// without scanning both sides again, see cycle.
		quick := recheckDue && !fullDue && w.plan != nil
		if w.holds.Load() > 0 {
			w.update(func(s *State) { s.Phase = Held })
			due = false
		} else if !due {
			if f, err := w.pair.Fingerprint(ctx); err == nil && f != fp {
				due = true
			}
		}
		if due {
			// The fingerprint is taken before the scan, so a change during
			// the cycle triggers the next one. A quick cycle scans nothing.
			if f, err := w.pair.Fingerprint(ctx); err == nil && !quick {
				fp = f
			}
			pending, wroteLocal := w.cycle(ctx, quick)
			if wroteLocal {
				if f, err := w.pair.Fingerprint(ctx); err == nil {
					fp = f
				}
			}
			if !quick {
				nextFull = time.Now().Add(o.RemoteInterval)
			}
			recheck = time.Time{}
			if pending {
				recheck = time.Now().Add(o.Settle)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-w.wake:
			nextFull = time.Time{}
		}
	}
}

// cycle compares once and applies the changes that are stable. A change is
// stable when it looked the same in two cycles.
//
// A quick cycle does not compare again. It takes the changes that the last
// full cycle saw and did not apply yet (w.plan) and applies them. Apply
// checks each file with a stat right before the copy, so a file that changed
// since the comparison is skipped and the next full cycle looks at it again.
// That is the same test as a second comparison, without scanning the local
// directory and running find on the server a second time.
func (w *worker) cycle(ctx context.Context, quick bool) (pending, wroteLocal bool) {
	w.cycleMu.Lock()
	defer w.cycleMu.Unlock()
	if w.holds.Load() > 0 || ctx.Err() != nil {
		return false, false
	}
	o := w.e.o
	if w.gitBusy() { // a checkout or rebase is running, look again soon
		w.update(func(s *State) { s.Phase, s.Err = GitBusy, "" })
		return true, false
	}
	w.update(func(s *State) { s.Phase = Syncing })
	// Reloaded every cycle: the comparison view may have changed it.
	base, err := syncer.OpenBaseline(o.StateDir, o.Host, w.pair)
	if err != nil {
		w.fail(err)
		return false, false
	}
	var dec Decision
	if quick {
		dec = *w.plan
		dec.Forget = nil // logged and saved by the full cycle
		w.plan = nil
	} else {
		w.plan = nil
		w.e.compares.Add(1)
		t0 := time.Now()
		items, err := syncer.Compare(ctx, w.pair, base, nil)
		if err != nil {
			if ctx.Err() == nil {
				w.fail(err)
			}
			return false, false
		}
		dec = Plan(items, w.dir, w.link.Delete)
		// Where the time goes is in the link log, only when there is something to copy.
		if len(dec.Todo) > 0 {
			w.emit(Event{Text: fmt.Sprintf("compared %d files on both sides in %s", len(items), took(time.Since(t0)))})
		}
	}
	if w.needsOK(Summarize(dec)) {
		return false, false
	}
	reported := map[string]bool{}

	for _, it := range dec.Forget {
		delete(base.Files, it.Key)
		where := "on the server"
		if w.dir == Down {
			where = "locally"
		}
		w.emit(Event{Text: fmt.Sprintf("kept %s: %s (deleted on the other side, deletions are off)", where, it.Rel)})
	}

	seen := map[string]fileState{}
	var ready, notReady []syncer.Item
	for _, it := range dec.Todo {
		fs := fileState{l: it.L, r: it.R, a: it.Action}
		seen[it.Key] = fs
		if prev, ok := w.seen[it.Key]; ok && prev.equal(fs) {
			ready = append(ready, it)
		} else {
			notReady = append(notReady, it)
		}
	}
	w.seen = seen
	waiting := len(dec.Todo) - len(ready)

	issues := dec.Issues
	var bk *syncer.Backup
	done := 0
	stale := false // a file changed since the comparison, only a full cycle knows more
	for _, it := range ready {
		if ctx.Err() != nil {
			break
		}
		if bk == nil {
			bk = syncer.NewBackup(w.backupDir(), time.Now())
		}
		t0 := time.Now()
		w.update(func(s *State) { s.Copying = activity(it) })
		res := syncer.Apply(ctx, w.pair, []syncer.Item{it}, base, bk, nil)
		w.update(func(s *State) { s.Copying = "" })
		if res.Done == 1 {
			done++
			delete(w.seen, it.Key)
			local := it.Action == syncer.ToLeft || it.Action == syncer.DeleteLeft
			wroteLocal = wroteLocal || local
			text := describe(it) + timing(it, time.Since(t0))
			if (it.Action == syncer.RenameRight || it.Action == syncer.RenameLeft) && !w.pair.Renamed(it) {
				text = fmt.Sprintf("copied %s, its content differs from %s, which stays", it.Rel, it.From)
			}
			w.emit(Event{Text: text, WroteLocal: local, WroteRemote: !local})
			continue
		}
		if len(res.Failed) == 0 { // cancelled
			break
		}
		msg := res.Failed[0]
		if strings.Contains(msg, syncer.ErrChanged.Error()) {
			waiting++ // changed during the cycle, the next one retries
			stale = true
			continue
		}
		issues = append(issues, Issue{it.Rel, "failed: " + strings.TrimPrefix(msg, it.Rel+": ")})
		w.emitOnce("failed: "+msg, true, reported)
	}
	base.Heads = w.head
	saveErr := base.Save()
	if done > 0 {
		_ = syncer.PruneBackups(w.backupDir(), o.Keep)
	}
	for _, is := range issues {
		text := is.Text
		if is.Rel != "" {
			text = is.Rel + ": " + is.Text
		}
		w.emitOnce(text, false, reported)
	}
	w.reported = reported
	if saveErr != nil {
		w.fail(fmt.Errorf("saving the sync state: %w", saveErr))
		return waiting > 0, wroteLocal
	}
	if waiting == 0 { // everything approved is done
		w.switched = ""
		w.mu.Lock()
		w.approved = nil
		w.mu.Unlock()
	}
	w.update(func(s *State) {
		s.Phase, s.Err, s.LastSync = Idle, "", time.Now()
		s.Issues, s.Waiting = issues, waiting
		s.Pending, s.Reason = Summary{}, ""
	})
	if len(notReady) > 0 && !stale && waiting == len(notReady) {
		w.plan = &Decision{Todo: notReady, Issues: dec.Issues}
	}
	return waiting > 0, wroteLocal
}

func (w *worker) backupDir() string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, w.link.Name)
	return filepath.Join(w.e.o.BackupRoot, "auto", name)
}
