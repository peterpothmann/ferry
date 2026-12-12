package ui

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// F searches file and directory names below the current directory of the
// active side. Upper and lower case do not matter, * and ? are wildcards,
// text without wildcards matches anywhere in the name. On the server one
// find call does the work, locally (and over SFTP if find fails) ferry reads
// 8 directories at a time. Symbolic links to directories are not followed.
// Hits appear while the search runs, the list can be used at once. Enter
// goes to the directory of a hit with the cursor on it, o also opens the
// file. Tab in the input switches to the content of files, see grep.go.

const (
	maxSearchHits    = 5000
	searchWorkers    = 8                      // directories read at the same time
	searchFlushEvery = 200 * time.Millisecond // how often new hits reach the list
)

type searchHit struct {
	rel     string // "/"-separated, relative to the search root
	isDir   bool
	size    int64
	modTime time.Time
	line    int    // content search: line number, from 1
	text    string // content search: the line
}

type searchState struct {
	pane    int
	root    string
	pattern string
	content bool // the content of files, not names
	hits    []searchHit
	cut     bool // more than maxSearchHits
	running bool
	stopped bool // ended by Esc or Enter before it was done
	dir     string
	err     error
	ch      chan tea.Msg
	cancel  context.CancelFunc
	start   time.Time
	elapsed time.Duration
	cursor  int
	offset  int
	seq     int
}

type (
	// searchBatchMsg brings the hits found since the last batch and the
	// directory the walk is reading.
	searchBatchMsg struct {
		seq  int
		hits []searchHit
		dir  string
	}
	searchDoneMsg struct {
		seq int
		cut bool
		err error
	}
)

// searchGlob turns what was typed into a lower case glob: "out" becomes
// "*out*", "*.nc" stays.
func searchGlob(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !strings.ContainsAny(s, "*?[") {
		s = "*" + s + "*"
	}
	return s
}

func (m *Model) askSearch() tea.Cmd {
	i := m.active
	last := ""
	if m.search != nil {
		last = m.search.pattern
	}
	title := func(m *Model) string {
		if m.searchContent {
			return "Find text in the files below " + m.location(i) + "  (Tab: names)"
		}
		return "Find names below " + m.location(i) + " (* and ? are wildcards)  (Tab: text in files)"
	}
	cmd := m.openInput(title(m), last, func(m *Model, v string) tea.Cmd {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return m.startSearch(i, strings.TrimSpace(v))
	})
	m.inputTab = func(m *Model) {
		m.searchContent = !m.searchContent
		m.inputTitle = title(m)
	}
	return cmd
}

func (m *Model) stopSearch() {
	if s := m.search; s != nil && s.running {
		s.cancel()
		s.running, s.stopped = false, true
		s.elapsed = time.Since(s.start)
	}
}

func (m *Model) startSearch(i int, pattern string) tea.Cmd {
	content := m.searchContent
	m.pendingFind = nil
	glob := searchGlob(pattern)
	if _, err := path.Match(glob, ""); err != nil && !content {
		m.setErr(fmt.Errorf("pattern %q: %w", pattern, err))
		return nil
	}
	m.stopSearch()
	seq := 1
	if m.search != nil {
		seq = m.search.seq + 1
	}
	p := m.panes[i]
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan tea.Msg, 4)
	m.search = &searchState{pane: i, root: p.cwd, pattern: pattern, content: content, running: true, ch: ch,
		cancel: cancel, start: time.Now(), seq: seq}
	m.mode = modeSearch
	f, root := p.fs, p.cwd
	var r shell.Runner
	if f.IsRemote() {
		r = m.runners[i]
	}
	find := func(ctx context.Context, sink *searchSink) error { return findNames(ctx, f, r, root, glob, sink) }
	if content {
		find = func(ctx context.Context, sink *searchSink) error { return grepFiles(ctx, f, r, root, pattern, sink) }
	}
	go runSearch(ctx, cancel, ch, seq, find)
	return waitFor(ch)
}

// searchSink collects hits from the search goroutines until the flusher
// hands them to the UI.
type searchSink struct {
	mu      sync.Mutex
	pending []searchHit
	total   int
	cut     bool
	dir     string
	stop    context.CancelFunc // called when maxSearchHits is reached
}

// add takes a hit. It reports false once the list is full.
func (s *searchSink) add(h searchHit) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= maxSearchHits {
		if !s.cut {
			s.cut = true
			s.stop()
		}
		return false
	}
	s.total++
	s.pending = append(s.pending, h)
	return true
}

func (s *searchSink) reading(dir string) {
	s.mu.Lock()
	s.dir = dir
	s.mu.Unlock()
}

func (s *searchSink) take() ([]searchHit, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.pending
	s.pending = nil
	return h, s.dir
}

// runSearch searches and sends batches to ch until it is done or ctx is
// cancelled. It closes ch at the end, so a waiting command returns.
func runSearch(ctx context.Context, cancel context.CancelFunc, ch chan tea.Msg, seq int,
	find func(context.Context, *searchSink) error) {
	defer close(ch)
	defer cancel()
	// the search itself stops at maxSearchHits, the outer ctx at Esc
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	sink := &searchSink{stop: scancel}
	send := func(msg tea.Msg) bool {
		select {
		case ch <- msg:
			return true
		case <-ctx.Done():
			return false
		}
	}
	done := make(chan error, 1)
	go func() { done <- find(sctx, sink) }()
	tick := time.NewTicker(searchFlushEvery)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			hits, dir := sink.take()
			if !send(searchBatchMsg{seq: seq, hits: hits, dir: dir}) {
				return
			}
			sink.mu.Lock()
			cut := sink.cut
			sink.mu.Unlock()
			if cut {
				err = nil // stopped on purpose
			}
			send(searchDoneMsg{seq: seq, cut: cut, err: err})
			return
		case <-tick.C:
			hits, dir := sink.take()
			if !send(searchBatchMsg{seq: seq, hits: hits, dir: dir}) {
				return
			}
		}
	}
}

func (m *Model) onSearchBatch(msg searchBatchMsg) tea.Cmd {
	s := m.search
	if s == nil || s.seq != msg.seq || !s.running {
		return nil
	}
	s.hits = append(s.hits, msg.hits...)
	s.dir = msg.dir
	return waitFor(s.ch)
}

func (m *Model) onSearchDone(msg searchDoneMsg) {
	s := m.search
	if s == nil || s.seq != msg.seq || !s.running {
		return
	}
	s.running, s.cut, s.err = false, msg.cut, msg.err
	s.elapsed = time.Since(s.start)
}

// findNames hands every entry below root whose lower case name matches glob
// to sink. With a runner it asks find on the server and walks over SFTP only
// if find is not there or fails before any hit.
func findNames(ctx context.Context, f fsys.FS, r shell.Runner, root, glob string, sink *searchSink) error {
	if r != nil {
		w := &findWriter{add: sink.add}
		_, err := r.Run(ctx, root, searchCommand(glob), w)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && w.started {
			return nil
		}
		if w.hits > 0 {
			return err
		}
	}
	return walkNames(ctx, f, root, glob, sink)
}

const searchMarker = "FERRY-SEARCH-BEGIN"

// searchCommand runs find for names matching glob, case-insensitive, and
// prints path, type, size and time separated by NUL bytes. stdbuf switches
// off the output buffer of find, so each hit arrives at once. Errors such as
// unreadable directories go nowhere, the hits that were found still count.
func searchCommand(glob string) string {
	return "printf '" + searchMarker + "\\0'; S=; command -v stdbuf >/dev/null 2>&1 && S='stdbuf -o0'; " +
		"$S find . -mindepth 1 -iname " + shell.Quote(glob) + ` -printf '%P\0%y\0%s\0%T@\0' 2>/dev/null; true`
}

// findWriter parses the output of searchCommand while it arrives. Anything
// before the marker (a login profile that prints) is dropped.
type findWriter struct {
	buf     []byte
	started bool
	hits    int
	full    bool
	add     func(searchHit) bool
}

func (w *findWriter) Write(p []byte) (int, error) {
	if w.full {
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	if !w.started {
		i := bytes.Index(w.buf, []byte(searchMarker+"\x00"))
		if i < 0 {
			return len(p), nil
		}
		w.started = true
		w.buf = w.buf[i+len(searchMarker)+1:]
	}
	for {
		h, rest, ok := nextRecord(w.buf)
		if !ok {
			break
		}
		w.buf = rest
		if !w.add(h) {
			w.full = true
			w.buf = nil
			break
		}
		w.hits++
	}
	return len(p), nil
}

// nextRecord takes one path, type, size, time record from b.
func nextRecord(b []byte) (searchHit, []byte, bool) {
	var f [4][]byte
	rest := b
	for k := range f {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return searchHit{}, b, false
		}
		f[k], rest = rest[:i], rest[i+1:]
	}
	size, _ := strconv.ParseInt(string(f[2]), 10, 64)
	sec, _ := strconv.ParseFloat(string(f[3]), 64)
	whole := int64(sec)
	return searchHit{rel: string(f[0]), isDir: string(f[1]) == "d", size: size,
		modTime: time.Unix(whole, int64((sec-float64(whole))*1e9))}, rest, true
}

// walkNames hands the entries below root whose name matches glob to sink.
func walkNames(ctx context.Context, f fsys.FS, root, glob string, sink *searchSink) error {
	return walkTree(ctx, f, root, sink, func(dir, rel string, e fsys.Entry) bool {
		if ok, _ := path.Match(glob, strings.ToLower(e.Name)); ok {
			return sink.add(searchHit{rel: rel, isDir: e.IsDir, size: e.Size, modTime: e.ModTime})
		}
		return true
	}, nil)
}

// walkTree reads the directories below root, searchWorkers at a time, and
// calls check for every entry. check returns false to stop the walk. skip
// leaves out directories by name (nil = none). The walk does not enter
// symbolic links and skips subdirectories it cannot read.
func walkTree(ctx context.Context, f fsys.FS, root string, sink *searchSink,
	check func(dir, rel string, e fsys.Entry) bool, skip func(name string) bool) error {
	es, err := f.ReadDir(root)
	if err != nil {
		return err
	}
	type job struct{ dir, rel string }
	var (
		mu     sync.Mutex
		cond   = sync.NewCond(&mu)
		queue  []job
		active int // workers reading a directory
	)
	// visit checks the entries of one directory and queues its subdirectories.
	visit := func(dir, prefix string, es []fsys.Entry) bool {
		var subs []job
		for _, e := range es {
			rel := e.Name
			if prefix != "" {
				rel = prefix + "/" + e.Name
			}
			if ctx.Err() != nil || !check(dir, rel, e) {
				return false
			}
			if e.IsDir && !e.IsLink && (skip == nil || !skip(e.Name)) {
				subs = append(subs, job{f.Join(dir, e.Name), rel})
			}
		}
		mu.Lock()
		queue = append(queue, subs...)
		mu.Unlock()
		cond.Broadcast()
		return true
	}
	if !visit(root, "", es) {
		return nil
	}
	stop := context.AfterFunc(ctx, func() { mu.Lock(); cond.Broadcast(); mu.Unlock() })
	defer stop()
	var wg sync.WaitGroup
	for range searchWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				for len(queue) == 0 && active > 0 && ctx.Err() == nil {
					cond.Wait()
				}
				if len(queue) == 0 || ctx.Err() != nil { // all read, or cancelled
					mu.Unlock()
					cond.Broadcast()
					return
				}
				j := queue[len(queue)-1] // depth first keeps the queue short
				queue = queue[:len(queue)-1]
				active++
				mu.Unlock()

				sink.reading(j.rel)
				ses, err := f.ReadDir(j.dir)
				ok := err != nil || visit(j.dir, j.rel, ses) // unreadable: skip it
				mu.Lock()
				active--
				mu.Unlock()
				cond.Broadcast()
				if !ok {
					return
				}
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// searchRows is how many hits the result list shows.
func (m *Model) searchRows() int {
	return max(m.height/2-4, 3)
}

func (m *Model) searchKey(k tea.KeyMsg) tea.Cmd {
	s := m.search
	rows := m.searchRows()
	switch k.String() {
	case "esc":
		m.stopSearch()
		m.mode = modeNormal
		return nil
	case "up", "k":
		s.cursor--
	case "down", "j":
		s.cursor++
	case "pgup":
		s.cursor -= rows
	case "pgdown":
		s.cursor += rows
	case "home", "g":
		s.cursor = 0
	case "end", "G":
		s.cursor = len(s.hits) - 1
	case "ctrl+f", "/":
		return m.askSearch()
	case "enter", "o":
		if s.cursor < 0 || s.cursor >= len(s.hits) {
			return nil
		}
		m.stopSearch()
		h := s.hits[s.cursor]
		p := m.panes[s.pane]
		parts := strings.Split(h.rel, "/")
		dir := p.fs.JoinParts(s.root, parts[:len(parts)-1])
		m.active = s.pane
		m.mode = modeNormal
		load := m.load(s.pane, dir, parts[len(parts)-1])
		if k.String() == "o" && !h.isDir {
			if s.content { // the viewer opens at the line, with the text marked
				m.pendingFind = &pendingFind{path: p.fs.Join(dir, parts[len(parts)-1]), text: s.pattern, line: h.line}
			}
			return func() tea.Msg {
				msg := load().(dirLoadedMsg)
				msg.open = true
				return msg
			}
		}
		return load
	}
	s.cursor = min(max(s.cursor, 0), max(len(s.hits)-1, 0))
	return nil
}

func (m *Model) searchView(inner int) string {
	s := m.search
	var b strings.Builder
	what := "Names matching"
	if s.content {
		what = "Lines containing"
	}
	title := fmt.Sprintf("%s %q below %s", what, s.pattern, m.panes[s.pane].fs.Label()+":"+s.root)
	b.WriteString(titleStyle.Render(ansi.Truncate(title, inner, "…")))
	rows := m.searchRows()
	if s.err != nil {
		b.WriteString("\n" + errStyle.Render(ansi.Truncate(s.err.Error(), inner, "…")))
	}
	if len(s.hits) == 0 {
		msg := "nothing found"
		if s.running {
			msg = fmt.Sprintf("searching … %s", time.Since(s.start).Round(time.Second))
			if s.dir != "" {
				msg += " · " + s.dir
			}
		}
		b.WriteString("\n" + dimStyle.Render(truncLeft(msg, inner)))
		if s.running {
			b.WriteString(strings.Repeat("\n", rows-1))
			b.WriteString("\n" + hints(inner, "Esc", "cancel"))
		} else {
			b.WriteString("\n" + hints(inner, "Ctrl+f", "new search", "Esc", "close"))
		}
		return b.String()
	}
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+rows {
		s.offset = s.cursor - rows + 1
	}
	const sizeW, timeW = 9, 16
	nameW := max(inner-2-sizeW-1-timeW-1, 10)
	for r := 0; r < rows; r++ {
		idx := s.offset + r
		if idx >= len(s.hits) {
			b.WriteString("\n")
			continue
		}
		h := s.hits[idx]
		if s.content {
			b.WriteString("\n" + contentRow(h, s.pattern, inner, idx == s.cursor))
			continue
		}
		name, size := h.rel, humanSize(h.size)
		if h.isDir {
			name, size = name+"/", "<DIR>"
		}
		t := ""
		if !h.modTime.IsZero() {
			t = h.modTime.Local().Format("2006-01-02 15:04")
		}
		row := "  " + padRight(truncLeft(name, nameW), nameW) + " " + padLeft(size, sizeW) + " " + padRight(t, timeW)
		st := plainStyle
		if h.isDir {
			st = dirStyle
		}
		if idx == s.cursor {
			st = st.Background(cursorBgActive)
		}
		b.WriteString("\n" + st.Render(padRight(row, inner)))
	}
	var count string
	switch {
	case s.running:
		count = fmt.Sprintf("%d found, searching … %s", len(s.hits), time.Since(s.start).Round(time.Second))
		if s.dir != "" {
			count += " · " + s.dir
		}
	case s.cut:
		count = fmt.Sprintf("stopped at %d hits, make the pattern narrower", len(s.hits))
	case s.stopped:
		count = fmt.Sprintf("%d found, search stopped after %s", len(s.hits), s.elapsed.Round(100*time.Millisecond))
	default:
		count = fmt.Sprintf("%d found in %s", len(s.hits), s.elapsed.Round(100*time.Millisecond))
	}
	keys := []string{"Enter", "go there", "o", "open", "Ctrl+f", "new search", "Esc", "close"}
	if s.running {
		keys[len(keys)-1] = "stop"
	}
	help := hints(inner/2, keys...)
	count = truncLeft(count, max(inner-ansi.StringWidth(help)-2, 10))
	b.WriteString("\n" + dimStyle.Render(count) + "  " + help)
	return b.String()
}
