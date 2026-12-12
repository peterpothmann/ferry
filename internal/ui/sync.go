package ui

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"ferry/internal/autosync"
	"ferry/internal/fsys"
	"ferry/internal/render"
	"ferry/internal/syncer"

	"github.com/aymanbagabas/go-udiff"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// syncView compares the left and right directory and applies chosen actions.
// Nothing is written before the user confirms "apply".
type syncView struct {
	pair      syncer.Pair
	base      *syncer.Baseline
	items     []syncer.Item
	visible   []int // indices into items
	cursor    int
	offset    int
	showEqual bool
	busy      string // progress text while comparing or applying
	cancel    context.CancelFunc
	err       error
	compared  bool
	ret       mode   // mode after closing
	release   func() // ends the hold on a link of this pair
	wait      func() // waits until a running cycle of that link ended
}

type (
	syncProgressMsg struct {
		text string
		ch   chan tea.Msg
	}
	syncComparedMsg struct {
		items []syncer.Item
		err   error
	}
	syncAppliedMsg struct {
		res     syncer.ApplyResult
		backup  string
		saveErr error
	}
)

var (
	statusLabel = map[syncer.Status]string{
		syncer.Equal:        "equal",
		syncer.NewLeft:      "new local",
		syncer.NewRight:     "new server",
		syncer.ChangedLeft:  "changed local",
		syncer.ChangedRight: "changed server",
		syncer.DeletedLeft:  "deleted local",
		syncer.DeletedRight: "deleted server",
		syncer.Conflict:     "CONFLICT",
		syncer.Unsyncable:   "cannot sync",
	}
	actionLabel = map[syncer.Action]string{
		syncer.Skip:        "  ·  ",
		syncer.ToRight:     "  →  ",
		syncer.ToLeft:      "  ←  ",
		syncer.DeleteLeft:  "del L",
		syncer.DeleteRight: "del R",
		syncer.KeepBoth:    "both ",
	}
	conflictStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203"))
	deleteStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
	newStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	changedStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
)

func statusStyle(s syncer.Status) lipgloss.Style {
	switch s {
	case syncer.Conflict:
		return conflictStyle
	case syncer.DeletedLeft, syncer.DeletedRight:
		return deleteStyle
	case syncer.NewLeft, syncer.NewRight:
		return newStyle
	case syncer.ChangedLeft, syncer.ChangedRight:
		return changedStyle
	}
	return dimStyle
}

func (m *Model) openSync() tea.Cmd {
	l, r := m.panes[0], m.panes[1]
	if l.cwd == "" || r.cwd == "" {
		return nil
	}
	return m.openSyncFor(l.cwd, r.cwd, modeNormal)
}

func (m *Model) openSyncFor(local, remote string, ret mode) tea.Cmd {
	l, r := m.panes[0], m.panes[1]
	pair := syncer.Pair{
		Left: l.fs, Right: r.fs, LeftRoot: local, RightRoot: remote,
		RightRunner: m.runners[1], Ignore: m.cfg.SyncIgnore,
	}
	base, err := syncer.OpenBaseline(m.cfg.SyncStateDir(), m.host, pair)
	if err != nil {
		m.setErr(fmt.Errorf("sync state: %w", err))
		return nil
	}
	m.syncv = &syncView{pair: pair, base: base, ret: ret, release: func() {}, wait: func() {}}
	m.mode = modeSync
	m.setStatus("")
	if m.engine != nil {
		// The link of this pair pauses while the comparison is open.
		m.syncv.release, m.syncv.wait = m.engine.Hold(local, remote)
		if st, ok := m.engine.Linked(local, remote); ok {
			if st.Phase == autosync.Locked {
				m.setErr(fmt.Errorf("link %s runs in another ferry process, close it before applying changes here", st.Link.Name))
			} else {
				m.setStatus("link " + st.Link.Name + " is on hold while the comparison is open")
			}
		}
	}
	return m.syncCompare()
}

// runSync runs work in the background and forwards its progress texts.
func runSync(s *syncView, label string, work func(ctx context.Context, report func(string)) tea.Msg) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.busy, s.err = cancel, label, nil
	ch := make(chan tea.Msg, 16)
	go func() {
		ch <- work(ctx, func(t string) {
			select {
			case ch <- syncProgressMsg{text: t, ch: ch}:
			default:
			}
		})
	}()
	return waitFor(ch)
}

func (m *Model) syncCompare() tea.Cmd {
	s := m.syncv
	pair, base, wait := s.pair, s.base, s.wait
	return runSync(s, "scanning …", func(ctx context.Context, report func(string)) tea.Msg {
		report("waiting for the link to finish its sync …")
		wait()
		// reload: the link may have synced since the view opened
		if b, err := syncer.LoadBaseline(filepath.Dir(base.LockPath()), base.Host, base.Left, base.Right); err == nil {
			*base = *b
		}
		items, err := syncer.Compare(ctx, pair, base, report)
		if err == nil {
			err = base.Save()
		}
		return syncComparedMsg{items: items, err: err}
	})
}

func (m *Model) onSyncMsg(msg tea.Msg) tea.Cmd {
	s := m.syncv
	switch msg := msg.(type) {
	case syncProgressMsg:
		if s != nil && s.busy != "" {
			s.busy = msg.text
		}
		return waitFor(msg.ch)
	case syncComparedMsg:
		if s == nil {
			return nil
		}
		s.busy, s.cancel = "", nil
		if msg.err != nil {
			s.err = msg.err
			return nil
		}
		s.items, s.compared = msg.items, true
		s.rebuild()
	case syncAppliedMsg:
		if s == nil {
			return nil
		}
		s.busy, s.cancel = "", nil
		r := msg.res
		text := fmt.Sprintf("✓ %d change(s) applied", r.Done)
		switch {
		case r.Err != nil:
			m.setErr(fmt.Errorf("%s after %d change(s)", r.Err, r.Done))
		case len(r.Failed) > 0:
			m.setErr(fmt.Errorf("%d applied, %d failed: %s", r.Done, len(r.Failed), preview(r.Failed, 2)))
		case msg.saveErr != nil:
			m.setErr(fmt.Errorf("%s, but saving the sync state failed: %w", text, msg.saveErr))
		default:
			m.setStatus(text + " · backups in " + msg.backup)
		}
		return m.syncCompare()
	}
	return nil
}

func (s *syncView) rebuild() {
	key := ""
	if c, ok := s.current(); ok {
		key = c.Key
	}
	s.visible = s.visible[:0]
	for i, it := range s.items {
		if s.showEqual || it.Status != syncer.Equal {
			s.visible = append(s.visible, i)
		}
	}
	s.cursor = 0
	for vi, i := range s.visible {
		if s.items[i].Key == key {
			s.cursor = vi
		}
	}
}

func (s *syncView) current() (*syncer.Item, bool) {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return nil, false
	}
	return &s.items[s.visible[s.cursor]], true
}

func (s *syncView) move(d int) {
	s.cursor += d
	if s.cursor >= len(s.visible) {
		s.cursor = len(s.visible) - 1
	}
	if s.cursor < 0 {
		s.cursor = 0
	}
}

func (m *Model) syncKey(k tea.KeyMsg) tea.Cmd {
	s := m.syncv
	key := k.String()
	if s.busy != "" {
		if key == "esc" || key == "ctrl+c" {
			s.cancel()
			s.busy = "stopping …"
		}
		return nil
	}
	rows := m.height - 5
	switch key {
	case "esc":
		s.release()
		m.syncv = nil
		m.mode = s.ret
		return tea.Batch(m.reload(0), m.reload(1))
	case "up", "k":
		s.move(-1)
	case "down", "j":
		s.move(1)
	case "pgup":
		s.move(-rows)
	case "pgdown":
		s.move(rows)
	case "home":
		s.cursor = 0
	case "end":
		s.cursor = len(s.visible) - 1
	case "right", "l", ">":
		m.syncSet(syncer.ToRight)
	case "left", "h", "<":
		m.syncSet(syncer.ToLeft)
	case "x", "delete":
		if it, ok := s.current(); ok {
			if it.L != nil && it.R == nil {
				m.syncSet(syncer.DeleteLeft)
			} else {
				m.syncSet(syncer.DeleteRight)
			}
		}
	case "b":
		m.syncSet(syncer.KeepBoth)
	case " ", "-":
		m.syncSet(syncer.Skip)
	case "e":
		s.showEqual = !s.showEqual
		s.rebuild()
	case "r", "ctrl+r":
		return m.syncCompare()
	case "d", "enter":
		return m.syncDiff()
	case "a":
		m.askSyncApply(false)
	case "A":
		m.askSyncApply(true)
	}
	return nil
}

func (m *Model) syncSet(a syncer.Action) {
	s := m.syncv
	it, ok := s.current()
	if !ok {
		return
	}
	if !it.Allowed(a) {
		m.setErr(fmt.Errorf("%s: not possible for %s", strings.TrimSpace(actionLabel[a]), it.Rel))
		return
	}
	it.Action = a
	m.setStatus("")
	s.move(1)
}

func (m *Model) askSyncApply(auto bool) {
	s := m.syncv
	var sel []syncer.Item
	var toR, toL, del, both, open int
	for _, it := range s.items {
		if it.Action == syncer.Skip || (auto && !it.Status.Unambiguous()) {
			if it.Status == syncer.Conflict || it.Status == syncer.DeletedLeft || it.Status == syncer.DeletedRight {
				open++
			}
			continue
		}
		sel = append(sel, it)
		switch it.Action {
		case syncer.ToRight:
			toR++
		case syncer.ToLeft:
			toL++
		case syncer.DeleteLeft, syncer.DeleteRight:
			del++
		case syncer.KeepBoth:
			both++
		}
	}
	if len(sel) == 0 {
		m.setStatus("nothing to apply")
		return
	}
	title := "Apply %d change(s)?"
	if auto {
		title = "Apply %d unambiguous change(s)? Conflicts and deletions stay untouched."
	}
	text := fmt.Sprintf(title+"\n  %d → server   %d ← local   %d keep both", len(sel), toR, toL, both)
	if del > 0 {
		text += "\n  " + deleteStyle.Render(fmt.Sprintf("%d deletion(s)", del))
	}
	if open > 0 {
		text += fmt.Sprintf("\n  %d conflict(s) or deletion(s) not decided, they stay as they are", open)
	}
	text += "\nOverwritten and deleted files are backed up first in\n  " + m.cfg.BackupRoot()
	m.openConfirm(text, func(m *Model) tea.Cmd { return m.syncApply(sel) })
}

func (m *Model) syncApply(items []syncer.Item) tea.Cmd {
	s := m.syncv
	pair, base := s.pair, s.base
	root, keep := m.cfg.BackupRoot(), m.cfg.SyncBackups
	bk := syncer.NewBackup(root, time.Now())
	return runSync(s, "applying …", func(ctx context.Context, report func(string)) tea.Msg {
		res := syncer.Apply(ctx, pair, items, base, bk, func(done, total int, rel string) {
			report(fmt.Sprintf("applying %d/%d  %s", done+1, total, rel))
		})
		saveErr := base.Save()
		_ = syncer.PruneBackups(root, keep)
		return syncAppliedMsg{res: res, backup: bk.Dir, saveErr: saveErr}
	})
}

// ---- diff --------------------------------------------------------------

func readAll(f fsys.FS, p string, size, max int64) (string, bool, error) {
	r, err := f.Open(p)
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	n := min(size, max)
	buf := make([]byte, n)
	got, err := io.ReadFull(r, buf) // one large read = concurrent SFTP requests
	if err != nil && err != io.ErrUnexpectedEOF {
		return "", false, err
	}
	return string(buf[:got]), size > max, nil
}

func (m *Model) syncDiff() tea.Cmd {
	s := m.syncv
	it, ok := s.current()
	if !ok {
		return nil
	}
	if it.L == nil || it.R == nil {
		m.setErr(fmt.Errorf("%s exists only on one side, nothing to compare", it.Rel))
		return nil
	}
	lp, rp := s.pair.FilePaths(*it)
	id := "diff:" + it.Key
	m.viewer = &viewer{path: id, name: "diff " + it.Rel, loading: true, match: -1}
	m.viewerReturn = modeSync
	m.mode = modeViewer
	pair, rel, max := s.pair, it.Rel, m.cfg.ViewerMaxBytes
	lsize, rsize := it.L.Size, it.R.Size
	return func() tea.Msg {
		a, cutA, err := readAll(pair.Left, lp, lsize, max)
		if err != nil {
			return viewLoadedMsg{path: id, err: err}
		}
		b, cutB, err := readAll(pair.Right, rp, rsize, max)
		if err != nil {
			return viewLoadedMsg{path: id, err: err}
		}
		return viewLoadedMsg{path: id, doc: diffDocument(rel, a, b, cutA || cutB)}
	}
}

var (
	diffAdd  = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	diffDel  = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	diffHunk = lipgloss.NewStyle().Foreground(lipgloss.Color("51"))
)

// diffDocument shows "-" for the local and "+" for the server version.
func diffDocument(rel, local, server string, cut bool) render.Document {
	doc := render.Document{Kind: "- local  + server"}
	if strings.IndexByte(local, 0) >= 0 || strings.IndexByte(server, 0) >= 0 {
		doc.Lines = []string{"binary files differ"}
		doc.Plain = doc.Lines
		return doc
	}
	crA, crB := strings.Contains(local, "\r\n"), strings.Contains(server, "\r\n")
	if crA != crB {
		doc.Notes = append(doc.Notes, "line endings differ (CRLF vs LF)")
	}
	if cut {
		doc.Notes = append(doc.Notes, "only the start of the files is compared")
	}
	local = strings.ReplaceAll(local, "\r\n", "\n")
	server = strings.ReplaceAll(server, "\r\n", "\n")
	u := udiff.Unified("local/"+rel, "server/"+rel, local, server)
	if u == "" {
		doc.Lines = []string{"(content is identical apart from line endings)"}
		doc.Plain = doc.Lines
		return doc
	}
	for _, line := range strings.Split(strings.TrimRight(u, "\n"), "\n") {
		line = strings.ReplaceAll(line, "\t", "    ")
		styled := line
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
			styled = titleStyle.Render(line)
		case strings.HasPrefix(line, "@@"):
			styled = diffHunk.Render(line)
		case strings.HasPrefix(line, "+"):
			styled = diffAdd.Render(line)
		case strings.HasPrefix(line, "-"):
			styled = diffDel.Render(line)
		}
		doc.Lines = append(doc.Lines, styled)
		doc.Plain = append(doc.Plain, line)
	}
	return doc
}

// ---- view --------------------------------------------------------------

func fileInfo(i *syncer.Info) string {
	if i == nil {
		return "missing"
	}
	return humanSize(i.Size) + " " + time.Unix(i.MTime, 0).Format("2006-01-02 15:04")
}

func (m *Model) renderSync(h int) string {
	s, w := m.syncv, m.width
	var b strings.Builder
	title := fmt.Sprintf("Compare  %s:%s  ↔  %s:%s",
		s.pair.Left.Label(), s.pair.LeftRoot, s.pair.Right.Label(), s.pair.RightRoot)
	b.WriteString(titleStyle.Render(padRight(truncLeft(title, w), w)) + "\n")

	counts := map[syncer.Status]int{}
	for _, it := range s.items {
		counts[it.Status]++
	}
	diff := len(s.items) - counts[syncer.Equal]
	var summary string
	switch {
	case s.busy != "":
		summary = s.busy + "  (Esc stops)"
	case s.err != nil:
		summary = errStyle.Render(s.err.Error())
	case !s.compared:
		summary = ""
	default:
		summary = fmt.Sprintf("%d differ · %s · %d deletion(s) · %d equal",
			diff,
			conflictStyle.Render(fmt.Sprintf("%d conflict(s)", counts[syncer.Conflict])),
			counts[syncer.DeletedLeft]+counts[syncer.DeletedRight],
			counts[syncer.Equal])
		if !s.showEqual {
			summary += dimStyle.Render(" (e shows them)")
		}
	}
	b.WriteString(ansi.Truncate(summary, w, "…") + "\n")

	rows := h - 5
	if rows < 1 {
		rows = 1
	}
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+rows {
		s.offset = s.cursor - rows + 1
	}
	const stW, actW = 15, 6
	pathW := w - stW - actW - 2
	for r := 0; r < rows; r++ {
		vi := s.offset + r
		if vi >= len(s.visible) {
			if vi == 0 && s.compared && s.busy == "" {
				b.WriteString(okStyle.Render("No differences. Both sides are in sync.") + "\n")
			} else {
				b.WriteString("\n")
			}
			continue
		}
		it := s.items[s.visible[vi]]
		st := statusStyle(it.Status).Render(padRight(statusLabel[it.Status], stW))
		act := actionLabel[it.Action]
		if it.Action == syncer.DeleteLeft || it.Action == syncer.DeleteRight {
			act = deleteStyle.Render(act)
		}
		path := padRight(ansi.Truncate(it.Rel, pathW, "…"), pathW)
		line := st + " " + padRight(act, actW) + " " + path
		if vi == s.cursor {
			line = lipgloss.NewStyle().Background(cursorBgActive).Render(ansi.Strip(line))
		}
		b.WriteString(line + "\n")
	}

	detail := ""
	if it, ok := s.current(); ok {
		detail = "local: " + fileInfo(it.L) + "   server: " + fileInfo(it.R)
		if it.Reason != "" {
			detail += "   · " + it.Reason
		}
	}
	b.WriteString(dimStyle.Render(ansi.Truncate(detail, w, "…")) + "\n")
	status := ansi.Truncate(m.status, w, "…")
	if m.statusErr {
		status = errStyle.Render(status)
	} else {
		status = okStyle.Render(status)
	}
	b.WriteString(status + "\n")
	b.WriteString(hints(w, "→ ←", "direction", "x", "delete", "b", "keep both", "Space", "skip",
		"d", "diff", "a", "apply", "A", "apply unambiguous", "e", "equal", "r", "rescan", "Esc", "close"))
	return b.String()
}
