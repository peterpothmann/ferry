package ui

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"time"

	"ferry/internal/fsys"
	"ferry/internal/render"

	tea "github.com/charmbracelet/bubbletea"
)

// Follow mode: every open file tab checks its file a few times per second,
// like tail -f. New lines are read from where the last read stopped and
// appended, the view stays at the end if it was there. A file that shrank or
// was rewritten in place is loaded again. Tables, JSON and binary files are
// always loaded again, at most every followReload.
//
// The size comes from the open file handle, not from a directory listing:
// on Windows the listing lags behind a file another program is writing.

const (
	viewTickEvery = 250 * time.Millisecond
	followLocal   = 250 * time.Millisecond
	followRemote  = time.Second // one SFTP stat per tab and second
	followReload  = 3 * time.Second
)

type (
	viewTickMsg   struct{}
	viewPolledMsg struct {
		v      *viewer
		size   int64
		mtime  time.Time
		same   bool   // nothing to read
		reload bool   // load the file again
		data   []byte // bytes from the viewer's off to the end of the file
		err    error
	}
)

func defaultViewTick() tea.Cmd {
	return tea.Tick(viewTickEvery, func(time.Time) tea.Msg { return viewTickMsg{} })
}

// startViewTick starts the check loop if a tab follows its file.
func (m *Model) startViewTick() tea.Cmd {
	if m.viewTicking || !slices.ContainsFunc(m.tabs, func(v *viewer) bool { return v.follow }) {
		return nil
	}
	m.viewTicking = true
	return m.viewTick()
}

func (m *Model) onViewTick() tea.Cmd {
	m.viewTicking = false
	now := time.Now()
	var cmds []tea.Cmd
	for _, v := range m.tabs {
		if !v.follow || v.polling || v.loading || v.err != nil {
			continue
		}
		every := followLocal
		if v.fs.IsRemote() {
			every = followRemote
		}
		if !v.appendable && !v.headOnly() {
			every = max(every, followReload)
		}
		if now.Sub(v.lastPoll) < every-viewTickEvery/2 {
			continue
		}
		v.polling, v.lastPoll = true, now
		cmds = append(cmds, pollView(v))
	}
	cmds = append(cmds, m.startViewTick())
	return tea.Batch(cmds...)
}

// headOnly is a file larger than the limit that shows its start: what is
// appended is not on screen, only the size in the title changes.
func (v *viewer) headOnly() bool { return v.cut && !v.tail }

// pollView checks the file and reads what was added. It reads from sigLen
// bytes before the old end, so a file rewritten in place shows up as a
// mismatch and is loaded again.
func pollView(v *viewer) tea.Cmd {
	f, p := v.fs, v.path
	size, mtime, off, sig := v.size, v.mtime, v.off, v.sig
	head, appendable := v.headOnly(), v.appendable
	return func() tea.Msg {
		msg := viewPolledMsg{v: v}
		var info fsys.Entry
		if f.IsRemote() { // a stat is one round trip, open + read + close are three
			e, err := f.Stat(p)
			if err != nil {
				msg.err = err
				return msg
			}
			if e.Size == size && e.ModTime.Equal(mtime) {
				msg.size, msg.mtime, msg.same = size, mtime, true
				return msg
			}
			info = e
		}
		r, err := f.Open(p)
		if err != nil {
			msg.err = err
			return msg
		}
		defer r.Close()
		if !f.IsRemote() {
			if st, ok := r.(statter); ok {
				fi, err := st.Stat()
				if err != nil {
					msg.err = err
					return msg
				}
				info.Size, info.ModTime = fi.Size(), fi.ModTime()
			} else if info.Size, err = r.Seek(0, io.SeekEnd); err != nil {
				msg.err = err
				return msg
			}
		}
		msg.size, msg.mtime = info.Size, info.ModTime
		switch {
		case info.Size == size && info.ModTime.Equal(mtime), head:
			msg.same = true
			return msg
		case !appendable || info.Size < size || info.Size-off > followMaxRead:
			msg.reload = true
			return msg
		}
		start := off - int64(len(sig))
		if _, err := r.Seek(start, io.SeekStart); err != nil {
			msg.err = err
			return msg
		}
		data := make([]byte, info.Size-start)
		n, err := io.ReadFull(r, data)
		if err != nil && err != io.ErrUnexpectedEOF {
			msg.err = err
			return msg
		}
		data = data[:n]
		if !bytes.HasPrefix(data, sig) {
			msg.reload = true
			return msg
		}
		msg.data = data[len(sig):]
		return msg
	}
}

// followMaxRead is the most a check appends. More than that is loaded again
// from the end, which is quicker than rendering it line by line.
const followMaxRead = 1 << 20

func (m *Model) onViewPolled(msg viewPolledMsg) tea.Cmd {
	v := msg.v
	if !slices.Contains(m.tabs, v) { // closed meanwhile
		return nil
	}
	v.polling = false
	if msg.err != nil {
		v.gone = msg.err // keep what is shown, the file may come back
		return nil
	}
	v.gone = nil
	switch {
	case msg.same:
		v.size, v.mtime = msg.size, msg.mtime
	case msg.reload:
		v.polling = true // until the reload arrives
		v.size = msg.size
		tail := v.tail || v.atEnd(m.height) // at the end: stay there in a large file
		return loadView(v, m.cfg.ViewerMaxBytes, tail, true, m.cfg.ViewerStyle)
	default:
		if n := v.appendData(msg.data, m.height, m.cfg.ViewerMaxBytes, m.cfg.ViewerStyle); n > 0 && m.viewer != v {
			v.unseen = true
		}
		v.size, v.mtime = msg.size, msg.mtime
	}
	return nil
}

// appendData adds what was read from the viewer's off onwards and reports
// how many lines were added. A last line without line break is shown and
// replaced at the next check.
func (v *viewer) appendData(data []byte, h int, limit int64, style string) int {
	if len(data) == 0 {
		return 0
	}
	atEnd := v.atEnd(h)
	if v.partial && len(v.doc.Lines) > 0 { // it comes again with the rest of the line
		n := len(v.doc.Lines) - 1
		v.bytes -= int64(len(v.doc.Plain[n]) + 1)
		v.doc.Lines, v.doc.Plain = v.doc.Lines[:n], v.doc.Plain[:n]
	}
	before := len(v.doc.Lines)
	if nl := bytes.LastIndexByte(data, '\n'); nl >= 0 {
		v.off += int64(nl + 1)
		v.sig = append(v.sig, data[:nl+1]...)
		v.sig = slices.Clone(v.sig[max(0, len(v.sig)-sigLen):])
	}
	v.partial = data[len(data)-1] != '\n'
	lines, plain := render.Continue(v.doc.Kind, strings.TrimSuffix(string(data), "\n"), style)
	v.doc.Lines = append(v.doc.Lines, lines...)
	v.doc.Plain = append(v.doc.Plain, plain...)
	for _, p := range plain {
		v.bytes += int64(len(p) + 1)
	}
	if v.bytes > limit {
		v.dropFront(limit * 9 / 10) // some room, so this does not run on every check
	}
	added := len(v.doc.Lines) - before
	if v.search != "" {
		v.refreshSearch()
	}
	if atEnd {
		v.toEnd(h)
		v.newLines = 0
	} else {
		v.newLines += added
	}
	return added
}

// dropFront removes lines from the top until at most keep bytes are shown,
// the viewer then shows the end of a file larger than the limit.
func (v *viewer) dropFront(keep int64) {
	k := 0
	for k < len(v.doc.Plain)-1 && v.bytes > keep {
		v.bytes -= int64(len(v.doc.Plain[k]) + 1)
		k++
	}
	if k == 0 {
		return
	}
	v.doc.Lines = slices.Clone(v.doc.Lines[k:])
	v.doc.Plain = slices.Clone(v.doc.Plain[k:])
	v.cut, v.tail = true, true
	if v.y < k {
		v.sub = 0
	}
	v.y = max(v.y-k, 0)
	v.selA, v.selB = v.selA-k, v.selB-k
	if v.selA < 0 || v.selB < 0 {
		v.sel, v.dragging = false, false
	}
	if v.match >= 0 {
		v.match = max(v.match-k, -1)
	}
}

// onViewLoaded takes the content of a file viewer, see loadView.
func (m *Model) onViewLoaded(v *viewer, msg viewLoadedMsg) {
	h := m.height
	atEnd := v.atEnd(h)
	v.loading = false
	if msg.refresh {
		v.polling = false
		if msg.err != nil { // keep what is shown
			v.gone = msg.err
			return
		}
	}
	v.err = msg.err
	if msg.err != nil {
		return
	}
	before := len(v.doc.Lines)
	v.doc, v.cut, v.tail = msg.doc, msg.cut, msg.tail
	v.size, v.mtime, v.off, v.sig, v.partial, v.bytes = msg.size, msg.mtime, msg.off, msg.sig, msg.partial, msg.bytes
	v.appendable = render.Appendable(v.doc.Kind, v.name)
	if msg.bytes == 0 && v.appendable { // empty file: no blank first line before what comes
		v.doc.Lines, v.doc.Plain = nil, nil
	}
	if !msg.refresh {
		v.setSearch(v.search) // keep the search across head/tail reloads
		v.y, v.sub, v.x = 0, 0, 0
		if v.tail {
			v.toEnd(h)
		}
		m.applyFind(v)
		return
	}
	v.refreshSearch()
	if v.sel && max(v.selA, v.selB) >= len(v.doc.Lines) {
		v.sel, v.dragging = false, false
	}
	if atEnd {
		v.toEnd(h)
		v.newLines = 0
	} else {
		v.scroll(0, h)
	}
	if m.viewer != v && len(v.doc.Lines) != before {
		v.unseen = true
	}
}
