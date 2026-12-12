package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/shell"

	tea "github.com/charmbracelet/bubbletea"
)

// Directory sizes and free space. D computes the size of every directory
// below the current one, sizeDepth levels deep, so the directories below show
// their sizes at once too. On the server one du does it, locally (and on a
// server without GNU du) ferry walks the tree itself. A size is the sum of
// the file sizes, like the sizes in the list, not the blocks on the disk.
// Links are not followed. The sizes stay until D runs again in that place.
// The footer of a pane shows the size of its directory and the free space
// of the file system.

const sizeDepth = 3

type sizeRun struct {
	dir    string
	cancel context.CancelFunc
}

type (
	sizesMsg struct {
		pane    int
		run     *sizeRun
		sizes   map[string]int64 // absolute path → bytes
		partial bool             // some directories could not be read
		took    time.Duration
		err     error
	}
	spaceMsg struct {
		pane        int
		dir         string
		free, total int64
		err         error
	}
)

// dirSizes is D: start the sizes of the current directory, or stop them.
// One pane runs one du at a time.
func (m *Model) dirSizes() tea.Cmd {
	i := m.active
	p := m.panes[i]
	if p.sizing != nil {
		p.sizing.cancel()
		stop := p.sizing.dir == p.cwd
		p.sizing = nil
		if stop {
			m.setStatus("sizes stopped")
			return nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &sizeRun{dir: p.cwd, cancel: cancel}
	p.sizing = run
	f, r := p.fs, m.runners[i]
	m.setStatus(fmt.Sprintf("sizes of %s … %s stops", m.location(i), keyName(m.keys.label("ctrl+u"))))
	return func() tea.Msg {
		defer cancel()
		start := time.Now()
		sizes, partial, err := computeSizes(ctx, f, r, run.dir)
		return sizesMsg{pane: i, run: run, sizes: sizes, partial: partial, took: time.Since(start), err: err}
	}
}

func (m *Model) onSizes(msg sizesMsg) {
	p := m.panes[msg.pane]
	if p.sizing != msg.run { // stopped, or D started again
		return
	}
	p.sizing = nil
	dir := msg.run.dir
	if msg.err != nil {
		m.setErr(fmt.Errorf("sizes of %s: %w", dir, msg.err))
		return
	}
	if p.sizes == nil {
		p.sizes = map[string]int64{}
	}
	for k := range p.sizes { // a directory deleted since then loses its old size
		if _, below := p.fs.Rel(dir, k); below {
			delete(p.sizes, k)
		}
	}
	for k, v := range msg.sizes {
		p.sizes[k] = v
	}
	p.rebuild(p.currentName()) // the size order uses them
	text := fmt.Sprintf("%s: %s, %s", dir, humanSize(msg.sizes[dir]), msg.took.Round(100*time.Millisecond))
	if msg.partial {
		m.setErr(fmt.Errorf("%s · some directories could not be read (no permission), their sizes are too small", text))
		return
	}
	m.setStatus(text)
}

// computeSizes returns the size of dir and of the directories below it, up
// to sizeDepth levels, by absolute path.
func computeSizes(ctx context.Context, f fsys.FS, r shell.Runner, dir string) (map[string]int64, bool, error) {
	if f.IsRemote() && r != nil {
		sizes, partial, err := duSizes(ctx, f, r, dir)
		if !errors.Is(err, errNoDu) {
			return sizes, partial, err
		}
	}
	return walkSizes(ctx, f, dir)
}

var errNoDu = errors.New("no GNU du")

// duSizes runs one du on the server. -0 ends each line with NUL, so names
// with spaces survive, -b gives bytes. du ends with 1 when it could not read
// a directory, its sizes are still printed.
func duSizes(ctx context.Context, f fsys.FS, r shell.Runner, dir string) (map[string]int64, bool, error) {
	var out bytes.Buffer
	code, err := r.Run(ctx, dir, fmt.Sprintf("du -0 -b -d %d -- . 2>/dev/null", sizeDepth), &out)
	if err != nil {
		return nil, false, err
	}
	sizes := map[string]int64{}
	for _, rec := range strings.Split(out.String(), "\x00") {
		n, rel, ok := parseDu(rec)
		if !ok { // the login shell may print something first
			if i := strings.LastIndexByte(rec, '\n'); i >= 0 {
				n, rel, ok = parseDu(rec[i+1:])
			}
		}
		if !ok {
			continue
		}
		p := dir
		if rel = strings.TrimPrefix(rel, "./"); rel != "." {
			p = f.JoinParts(dir, strings.Split(rel, "/"))
		}
		sizes[p] = n
	}
	if _, ok := sizes[dir]; !ok {
		return nil, false, errNoDu
	}
	return sizes, code != 0, nil
}

// parseDu reads "12345\t./run".
func parseDu(rec string) (int64, string, bool) {
	num, rel, ok := strings.Cut(rec, "\t")
	if !ok || (rel != "." && !strings.HasPrefix(rel, "./")) {
		return 0, "", false
	}
	n, err := strconv.ParseInt(num, 10, 64)
	return n, rel, err == nil
}

// walkSizes reads the tree below dir itself, through the file system.
func walkSizes(ctx context.Context, f fsys.FS, dir string) (map[string]int64, bool, error) {
	sizes := map[string]int64{}
	partial := false
	var walk func(d string, depth int) (int64, error)
	walk = func(d string, depth int) (int64, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		es, err := f.ReadDir(d)
		if err != nil {
			if depth == 0 && len(es) == 0 {
				return 0, err
			}
			partial = true
		}
		var sum int64
		for _, e := range es {
			switch {
			case e.IsLink: // like du: the target does not count
			case e.IsDir:
				n, err := walk(f.Join(d, e.Name), depth+1)
				if err != nil {
					return 0, err
				}
				sum += n
			default:
				sum += e.Size
			}
		}
		if depth <= sizeDepth {
			sizes[d] = sum
		}
		return sum, nil
	}
	if _, err := walk(dir, 0); err != nil {
		return nil, false, err
	}
	return sizes, partial, nil
}

// fetchSpace asks for the free space of the file system of pane i.
func (m *Model) fetchSpace(i int) tea.Cmd {
	f, dir := m.panes[i].fs, m.panes[i].cwd
	return tea.Batch(func() tea.Msg {
		free, total, err := fsys.Space(f, dir)
		return spaceMsg{pane: i, dir: dir, free: free, total: total, err: err}
	}, m.fetchQuota(i))
}

func (m *Model) onSpace(msg spaceMsg) {
	p := m.panes[msg.pane]
	if msg.dir != p.cwd {
		return
	}
	p.free, p.total = -1, -1
	if msg.err == nil && msg.total > 0 {
		p.free, p.total = msg.free, msg.total
	}
}

// dirSize is the size of directory name in the pane's directory, if known.
func (p *pane) dirSize(name string) (int64, bool) {
	n, ok := p.sizes[p.fs.Join(p.cwd, name)]
	return n, ok
}
