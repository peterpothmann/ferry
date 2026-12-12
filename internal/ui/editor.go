package ui

import (
	"context"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ferry/internal/fsys"
	"ferry/internal/syncer"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// "e" in the viewer edits the open file inside ferry, locally or directly on
// the server. The editor has to be closed before another tab can be shown.
// Saving checks that the file on disk is still the version that was loaded.
// If a job or a colleague changed it, ferry asks instead of overwriting. The
// previous server version goes to the backup directory. Line endings (CRLF
// or LF) and a UTF-8 byte order mark are kept.

const (
	editorMaxBytes = 1 << 20
	tabWidth       = 4
	maxUndo        = 300
)

type textEditor struct {
	fs   fsys.FS
	path string
	name string
	disk fsys.Entry // the file as loaded or last saved

	lines []string
	crlf  bool
	bom   bool
	tabs  bool // indentation uses tabs

	row, col   int // cursor, col counts runes
	goal       int // display column kept while moving up and down, -1 = none
	top, left  int // scroll position
	topSeg     int // first shown screen row of line top when lines wrap
	sel        bool
	srow, scol int // selection anchor

	ver, savedVer int // dirty when they differ
	undo, redo    []edSnap
	lastOp        string // consecutive typing is undone in one step
	find          string
	rep           *replaceSession // set while stepping through matches
	saving        bool
	dragging      bool
}

type edSnap struct {
	lines    []string
	row, col int
	ver      int
}

type (
	editorLoadedMsg struct {
		fs    fsys.FS
		path  string
		text  string
		entry fsys.Entry
		err   error
	}
	editorSavedMsg struct {
		ed       *textEditor
		entry    fsys.Entry
		ver      int
		note     string
		target   string // set for a conflict copy
		close    bool
		conflict string
		err      error
	}
)

func loadEditor(f fsys.FS, p string) tea.Cmd {
	return func() tea.Msg {
		st, err := f.Stat(p)
		if err == nil && st.Size > editorMaxBytes {
			err = fmt.Errorf("the file has grown to %s, e edits files up to 1 MB, p opens it in the editor program", humanSize(st.Size))
		}
		var text string
		if err == nil {
			text, _, err = readAll(f, p, st.Size, editorMaxBytes)
		}
		return editorLoadedMsg{fs: f, path: p, text: text, entry: st, err: err}
	}
}

func (m *Model) onEditorLoaded(msg editorLoadedMsg) tea.Cmd {
	name := msg.fs.Base(msg.path)
	switch {
	case msg.err != nil:
		m.setErr(fmt.Errorf("%s: %w", name, msg.err))
		m.backToTab()
		return nil
	case strings.IndexByte(msg.text, 0) >= 0 || !utf8.ValidString(msg.text):
		m.setErr(fmt.Errorf("%s is not a UTF-8 text file, p opens it in its program", name))
		m.backToTab()
		return nil
	}
	ed := newTextEditor(msg.text)
	ed.fs, ed.path, ed.name, ed.disk = msg.fs, msg.path, name, msg.entry
	if m.editorLine > 0 { // opened from the viewer: same place
		ed.row = min(m.editorLine, len(ed.lines)-1)
		ed.top = ed.row
		m.editorLine = 0
	}
	m.editor = ed
	m.viewer = nil // the tab it came from is shown again by leaveEditor
	m.mode = modeEditor
	m.setStatus("")
	return nil
}

func newTextEditor(text string) *textEditor {
	ed := &textEditor{goal: -1}
	if strings.HasPrefix(text, "\uFEFF") {
		ed.bom, text = true, strings.TrimPrefix(text, "\uFEFF")
	}
	if strings.Contains(text, "\r\n") {
		ed.crlf, text = true, strings.ReplaceAll(text, "\r\n", "\n")
	}
	ed.lines = strings.Split(text, "\n")
	for _, l := range ed.lines {
		if strings.HasPrefix(l, "\t") {
			ed.tabs = true
			break
		}
	}
	return ed
}

func (ed *textEditor) content() string {
	nl := "\n"
	if ed.crlf {
		nl = "\r\n"
	}
	s := strings.Join(ed.lines, nl)
	if ed.bom {
		s = "\uFEFF" + s
	}
	return s
}

func (ed *textEditor) dirty() bool { return ed.ver != ed.savedVer }

// ---- editing ------------------------------------------------------------

func (ed *textEditor) runes(r int) []rune { return []rune(ed.lines[r]) }

func (ed *textEditor) snapshot(op string) {
	if op == "type" && ed.lastOp == "type" {
		return // one undo step for a run of typed characters
	}
	ed.lastOp = op
	ed.undo = append(ed.undo, edSnap{append([]string(nil), ed.lines...), ed.row, ed.col, ed.ver})
	if len(ed.undo) > maxUndo {
		ed.undo = ed.undo[1:]
	}
	ed.redo = nil
}

func (ed *textEditor) changed() {
	ed.ver++
	ed.goal = -1
}

func (ed *textEditor) restore(from, to *[]edSnap) bool {
	if len(*from) == 0 {
		return false
	}
	s := (*from)[len(*from)-1]
	*from = (*from)[:len(*from)-1]
	*to = append(*to, edSnap{append([]string(nil), ed.lines...), ed.row, ed.col, ed.ver})
	ed.lines, ed.row, ed.col, ed.ver = s.lines, s.row, s.col, s.ver
	ed.sel, ed.lastOp, ed.goal = false, "", -1
	return true
}

// selection returns the selected range in text order.
func (ed *textEditor) selection() (r1, c1, r2, c2 int, ok bool) {
	if !ed.sel || (ed.srow == ed.row && ed.scol == ed.col) {
		return 0, 0, 0, 0, false
	}
	r1, c1, r2, c2 = ed.srow, ed.scol, ed.row, ed.col
	if r1 > r2 || (r1 == r2 && c1 > c2) {
		r1, c1, r2, c2 = r2, c2, r1, c1
	}
	return r1, c1, r2, c2, true
}

func (ed *textEditor) selectedText() string {
	r1, c1, r2, c2, ok := ed.selection()
	if !ok {
		return ""
	}
	if r1 == r2 {
		return string(ed.runes(r1)[c1:c2])
	}
	parts := []string{string(ed.runes(r1)[c1:])}
	parts = append(parts, ed.lines[r1+1:r2]...)
	parts = append(parts, string(ed.runes(r2)[:c2]))
	return strings.Join(parts, "\n")
}

func (ed *textEditor) deleteRange(r1, c1, r2, c2 int) {
	head := ed.runes(r1)[:c1]
	tail := ed.runes(r2)[c2:]
	ed.lines[r1] = string(head) + string(tail)
	ed.lines = append(ed.lines[:r1+1], ed.lines[r2+1:]...)
	ed.row, ed.col, ed.sel = r1, c1, false
}

func (ed *textEditor) deleteSelection() bool {
	r1, c1, r2, c2, ok := ed.selection()
	if ok {
		ed.deleteRange(r1, c1, r2, c2)
	}
	ed.sel = false
	return ok
}

func (ed *textEditor) insert(s string) {
	ed.deleteSelection()
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	line := ed.runes(ed.row)
	before, after := string(line[:ed.col]), string(line[ed.col:])
	parts := strings.Split(s, "\n")
	if len(parts) == 1 {
		ed.lines[ed.row] = before + s + after
		ed.col += utf8.RuneCountInString(s)
		ed.changed()
		return
	}
	last := parts[len(parts)-1]
	added := make([]string, 0, len(parts))
	added = append(added, before+parts[0])
	added = append(added, parts[1:len(parts)-1]...)
	added = append(added, last+after)
	ed.lines = append(ed.lines[:ed.row], append(added, ed.lines[ed.row+1:]...)...)
	ed.row += len(parts) - 1
	ed.col = utf8.RuneCountInString(last)
	ed.changed()
}

func (ed *textEditor) backspace() {
	if ed.deleteSelection() {
		ed.changed()
		return
	}
	switch {
	case ed.col > 0:
		ed.deleteRange(ed.row, ed.col-1, ed.row, ed.col)
	case ed.row > 0:
		n := len(ed.runes(ed.row - 1))
		ed.deleteRange(ed.row-1, n, ed.row, 0)
	default:
		return
	}
	ed.changed()
}

func (ed *textEditor) deleteForward() {
	if ed.deleteSelection() {
		ed.changed()
		return
	}
	n := len(ed.runes(ed.row))
	switch {
	case ed.col < n:
		ed.deleteRange(ed.row, ed.col, ed.row, ed.col+1)
	case ed.row < len(ed.lines)-1:
		ed.deleteRange(ed.row, n, ed.row+1, 0)
	default:
		return
	}
	ed.changed()
}

// newline keeps the indentation of the current line.
func (ed *textEditor) newline() {
	line := ed.runes(ed.row)
	i := 0
	for i < len(line) && i < ed.col && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	ed.insert("\n" + string(line[:i]))
}

func (ed *textEditor) tab() {
	if ed.tabs {
		ed.insert("\t")
		return
	}
	ed.insert(strings.Repeat(" ", tabWidth-ed.displayCol(ed.row, ed.col)%tabWidth))
}

// ---- cursor ---------------------------------------------------------------

func runeWidth(r rune, dc int) int {
	if r == '\t' {
		return tabWidth - dc%tabWidth
	}
	return ansi.StringWidth(string(r))
}

func (ed *textEditor) displayCol(row, col int) int {
	dc := 0
	for i, r := range ed.runes(row) {
		if i >= col {
			break
		}
		dc += runeWidth(r, dc)
	}
	return dc
}

func (ed *textEditor) colAt(row, goal int) int {
	dc := 0
	line := ed.runes(row)
	for i, r := range line {
		w := runeWidth(r, dc)
		if dc+w > goal {
			return i
		}
		dc += w
	}
	return len(line)
}

// startMove begins a cursor movement: with shift it starts or extends the
// selection, without it ends the selection.
func (ed *textEditor) startMove(shift bool) {
	ed.lastOp = ""
	if shift && !ed.sel {
		ed.sel, ed.srow, ed.scol = true, ed.row, ed.col
	} else if !shift {
		ed.sel = false
	}
}

func (ed *textEditor) vertical(d int) {
	if ed.goal < 0 {
		ed.goal = ed.displayCol(ed.row, ed.col)
	}
	ed.row = min(max(ed.row+d, 0), len(ed.lines)-1)
	ed.col = ed.colAt(ed.row, ed.goal)
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func (ed *textEditor) wordLeft() {
	if ed.col == 0 {
		if ed.row > 0 {
			ed.row--
			ed.col = len(ed.runes(ed.row))
		}
		return
	}
	line := ed.runes(ed.row)
	i := ed.col
	for i > 0 && !isWordRune(line[i-1]) {
		i--
	}
	for i > 0 && isWordRune(line[i-1]) {
		i--
	}
	ed.col = i
}

func (ed *textEditor) wordRight() {
	line := ed.runes(ed.row)
	if ed.col >= len(line) {
		if ed.row < len(ed.lines)-1 {
			ed.row++
			ed.col = 0
		}
		return
	}
	i := ed.col
	for i < len(line) && isWordRune(line[i]) {
		i++
	}
	for i < len(line) && !isWordRune(line[i]) {
		i++
	}
	ed.col = i
}

// lowerRunes returns line r in lower case for case-insensitive search, with
// the same rune positions as the original line.
func (ed *textEditor) lowerRunes(r int) []rune {
	line := []rune(strings.ToLower(ed.lines[r]))
	if len(line) != len(ed.runes(r)) {
		return ed.runes(r) // lower case changed the length, match exactly
	}
	return line
}

func matchAt(line, needle []rune, i int) bool {
	return i >= 0 && i+len(needle) <= len(line) && string(line[i:i+len(needle)]) == string(needle)
}

// selectMatch selects n runes from column i in row r, the cursor at the end.
func (ed *textEditor) selectMatch(r, i, n int) {
	ed.sel, ed.srow, ed.scol = true, r, i
	ed.row, ed.col = r, i+n
	ed.goal, ed.lastOp = -1, ""
}

// findPrev selects the previous occurrence of ed.find before the cursor (or
// before the selected match), ignoring case, and wraps around at the start.
func (ed *textEditor) findPrev() bool {
	needle := []rune(strings.ToLower(ed.find))
	if len(needle) == 0 {
		return false
	}
	row, end := ed.row, ed.col
	if r1, c1, _, _, ok := ed.selection(); ok {
		row, end = r1, c1
	}
	n := len(ed.lines)
	for k := 0; k <= n; k++ {
		r := ((row-k)%n + n) % n
		line := ed.lowerRunes(r)
		last := len(line) - len(needle)
		if k == 0 {
			last = min(last, end-1)
		}
		for i := last; i >= 0; i-- {
			if matchAt(line, needle, i) {
				ed.selectMatch(r, i, len(needle))
				return true
			}
		}
	}
	return false
}

// replaceSession steps through the matches of pattern, starting at the
// cursor, wrapping around once and ending where it started. Each match is
// replaced or skipped.
type replaceSession struct {
	pattern, repl      string
	startRow, startCol int
	wrapped            bool // past the end of the file, back at the top
	done, skipped      int
}

// findFrom returns the first match of needle at or after (row, col), without
// wrapping around.
func (ed *textEditor) findFrom(needle []rune, row, col int) (int, int, bool) {
	for r := row; r < len(ed.lines); r++ {
		line := ed.lowerRunes(r)
		start := 0
		if r == row {
			start = col
		}
		for i := start; i+len(needle) <= len(line); i++ {
			if matchAt(line, needle, i) {
				return r, i, true
			}
		}
	}
	return 0, 0, false
}

// repNext selects the next match of the replace session after the cursor.
// It reports false once every match has been visited.
func (ed *textEditor) repNext() bool {
	s := ed.rep
	needle := []rune(strings.ToLower(s.pattern))
	r, c, ok := ed.findFrom(needle, ed.row, ed.col)
	if !ok && !s.wrapped {
		s.wrapped = true
		r, c, ok = ed.findFrom(needle, 0, 0)
	}
	if !ok || (s.wrapped && (r > s.startRow || (r == s.startRow && c >= s.startCol))) {
		ed.sel = false
		return false
	}
	ed.selectMatch(r, c, len(needle))
	return true
}

// repReplace replaces the selected match. snap starts a new undo step.
func (ed *textEditor) repReplace(snap bool) {
	s := ed.rep
	r, c1, r2, c2, ok := ed.selection()
	needle := []rune(strings.ToLower(s.pattern))
	if !ok || r != r2 || c2-c1 != len(needle) || !matchAt(ed.lowerRunes(r), needle, c1) {
		return // the selection is not a match, e.g. after a mouse click
	}
	if snap {
		ed.snapshot("replace")
	}
	line := ed.runes(r)
	n := utf8.RuneCountInString(s.repl)
	ed.lines[r] = string(line[:c1]) + s.repl + string(line[c2:])
	if s.wrapped && r == s.startRow && c1 < s.startCol { // the start moves with the text
		s.startCol += n - (c2 - c1)
	}
	ed.row, ed.col, ed.sel = r, c1+n, false
	ed.changed()
	s.done++
}

// findNext selects the next occurrence of ed.find after the cursor,
// ignoring case, and wraps around at the end.
func (ed *textEditor) findNext() bool {
	needle := []rune(strings.ToLower(ed.find))
	if len(needle) == 0 {
		return false
	}
	n := len(ed.lines)
	for k := 0; k <= n; k++ {
		r := (ed.row + k) % n
		line := ed.lowerRunes(r)
		start := 0
		if k == 0 {
			start = ed.col
			if _, _, _, _, ok := ed.selection(); ok {
				start = ed.col // the cursor is at the end of the last match
			}
		}
		for i := start; i+len(needle) <= len(line); i++ {
			if matchAt(line, needle, i) {
				ed.selectMatch(r, i, len(needle))
				return true
			}
		}
	}
	return false
}

// ---- keys -----------------------------------------------------------------

func (m *Model) editorKey(k tea.KeyMsg) tea.Cmd {
	ed := m.editor
	rows := max(m.height-3, 1)
	textW := m.editorTextW()
	if k.Paste {
		ed.snapshot("paste")
		ed.insert(string(k.Runes))
		return nil
	}
	key := k.String()
	if ed.rep != nil {
		return m.replaceKey(key)
	}
	shift := strings.HasPrefix(key, "shift+")
	if shift {
		key = strings.TrimPrefix(key, "shift+")
	}
	switch key {
	case "esc":
		return m.closeEditor()
	case "alt+z":
		m.toggleWrap()
		return nil
	case "ctrl+s":
		return m.editorSave(false, "", false)
	case "ctrl+z":
		if !ed.restore(&ed.undo, &ed.redo) {
			m.setStatus("nothing to undo")
		}
		return nil
	case "ctrl+y":
		if !ed.restore(&ed.redo, &ed.undo) {
			m.setStatus("nothing to redo")
		}
		return nil
	case "ctrl+a":
		ed.sel, ed.srow, ed.scol = true, 0, 0
		ed.row = len(ed.lines) - 1
		ed.col = len(ed.runes(ed.row))
		m.setStatus(fmt.Sprintf("all %d lines marked · Ctrl+c copies, Ctrl+x cuts, typing replaces them, an arrow key unmarks", len(ed.lines)))
		return nil
	case "ctrl+c", "ctrl+x":
		text := ed.selectedText()
		if text == "" {
			return nil
		}
		m.copyText(text)
		if key == "ctrl+x" {
			ed.snapshot("cut")
			ed.deleteSelection()
			ed.changed()
		}
		return nil
	case "ctrl+v":
		if text := m.pasteText(); text != "" {
			ed.snapshot("paste")
			ed.insert(text)
		}
		return nil
	case "ctrl+f":
		return m.openInput("Find in "+ed.name, ed.find, func(m *Model, s string) tea.Cmd {
			m.editor.find = s
			m.editorFind()
			return nil
		})
	case "ctrl+b":
		return m.editorReplace()
	case "ctrl+g", "ctrl+down":
		m.editorFind()
		return nil
	case "ctrl+up":
		m.editorFindPrev()
		return nil
	case "enter":
		ed.snapshot("newline")
		ed.newline()
		return nil
	case "tab":
		ed.snapshot("type")
		ed.tab()
		return nil
	case "backspace":
		ed.snapshot("delete")
		ed.backspace()
		return nil
	case "delete":
		ed.snapshot("delete")
		ed.deleteForward()
		return nil
	}

	// movement
	moves := map[string]func(){
		"left": func() {
			if r1, c1, _, _, ok := ed.selection(); ok && !shift {
				ed.row, ed.col = r1, c1
				return
			}
			if ed.col > 0 {
				ed.col--
			} else if ed.row > 0 {
				ed.row--
				ed.col = len(ed.runes(ed.row))
			}
		},
		"right": func() {
			if _, _, r2, c2, ok := ed.selection(); ok && !shift {
				ed.row, ed.col = r2, c2
				return
			}
			if ed.col < len(ed.runes(ed.row)) {
				ed.col++
			} else if ed.row < len(ed.lines)-1 {
				ed.row++
				ed.col = 0
			}
		},
		"up":     func() { m.editorVertical(-1, textW) },
		"down":   func() { m.editorVertical(1, textW) },
		"pgup":   func() { m.editorVertical(-rows, textW) },
		"pgdown": func() { m.editorVertical(rows, textW) },
		"home": func() { // first non-blank character, then column 0
			line := ed.runes(ed.row)
			i := 0
			for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
			if ed.col == i {
				i = 0
			}
			ed.col = i
		},
		"end":        func() { ed.col = len(ed.runes(ed.row)) },
		"ctrl+home":  func() { ed.row, ed.col = 0, 0 },
		"ctrl+end":   func() { ed.row = len(ed.lines) - 1; ed.col = len(ed.runes(ed.row)) },
		"ctrl+left":  ed.wordLeft,
		"ctrl+right": ed.wordRight,
	}
	if mv, ok := moves[key]; ok {
		vertical := key == "up" || key == "down" || key == "pgup" || key == "pgdown"
		ed.startMove(shift)
		if !vertical {
			ed.goal = -1
		}
		mv()
		return nil
	}
	if k.Type == tea.KeyRunes || k.Type == tea.KeySpace {
		ed.snapshot("type")
		ed.insert(string(k.Runes))
	}
	return nil
}

func (m *Model) editorFind() {
	ed := m.editor
	if ed.find == "" {
		return
	}
	if ed.findNext() {
		m.setStatus("")
	} else {
		m.setErr(fmt.Errorf("%q not found", ed.find))
	}
}

func (m *Model) editorFindPrev() {
	ed := m.editor
	if ed.find == "" {
		return
	}
	if ed.findPrev() {
		m.setStatus("")
	} else {
		m.setErr(fmt.Errorf("%q not found", ed.find))
	}
}

// editorReplace asks for a text and its replacement, then steps through the
// matches from the cursor on. The search text is prefilled with a selection
// on one line, otherwise with the last search.
func (m *Model) editorReplace() tea.Cmd {
	ed := m.editor
	pattern := ed.find
	row, col := ed.row, ed.col
	if r1, c1, r2, _, ok := ed.selection(); ok {
		row, col = r1, c1 // a selected match is the first one
		if r1 == r2 {
			pattern = ed.selectedText()
		}
	}
	return m.openInput("Replace in "+ed.name, pattern, func(m *Model, pattern string) tea.Cmd {
		if pattern == "" {
			return nil
		}
		return m.openInput(fmt.Sprintf("Replace %q with", pattern), "", func(m *Model, repl string) tea.Cmd {
			ed := m.editor
			ed.find = pattern
			ed.rep = &replaceSession{pattern: pattern, repl: repl, startRow: row, startCol: col}
			ed.row, ed.col, ed.sel = row, col, false
			if !ed.repNext() {
				ed.rep = nil
				m.setErr(fmt.Errorf("%q not found", pattern))
				return nil
			}
			m.replaceStatus()
			return nil
		})
	})
}

func (m *Model) replaceStatus() {
	s := m.editor.rep
	m.setStatus(fmt.Sprintf("Replace %q with %q here? (%d replaced, %d skipped)", s.pattern, s.repl, s.done, s.skipped))
}

// replaceKey handles the keys while stepping through the matches:
// y or Enter replaces and goes on, n skips, a replaces this and all
// remaining matches in one undo step, Esc or q stops.
func (m *Model) replaceKey(key string) tea.Cmd {
	ed := m.editor
	s := ed.rep
	switch key {
	case "y", "enter":
		ed.repReplace(true)
	case "n":
		s.skipped++
	case "a":
		ed.snapshot("replace")
		ed.repReplace(false)
		for ed.repNext() {
			ed.repReplace(false)
		}
		m.endReplace()
		return nil
	case "esc", "q":
		m.endReplace()
		return nil
	default:
		return nil
	}
	if ed.repNext() {
		m.replaceStatus()
	} else {
		m.endReplace()
	}
	return nil
}

func (m *Model) endReplace() {
	ed := m.editor
	s := ed.rep
	ed.rep = nil
	ed.sel = false
	msg := fmt.Sprintf("%d replaced, %d skipped", s.done, s.skipped)
	if s.done > 0 {
		msg += " (Ctrl+z undoes)"
	}
	m.setStatus(msg)
}

func (m *Model) closeEditor() tea.Cmd {
	ed := m.editor
	if !ed.dirty() {
		return m.leaveEditor()
	}
	m.openMenu(ed.name+" has unsaved changes", []menuItem{
		{key: "s", label: "Save and close", run: func(m *Model) tea.Cmd { return m.editorSave(false, "", true) }},
		{key: "d", label: "Discard the changes and close", run: func(m *Model) tea.Cmd {
			cmd := m.leaveEditor()
			m.setStatus("changes to " + ed.name + " discarded")
			return cmd
		}},
		{key: "esc", label: "Keep editing", run: func(m *Model) tea.Cmd { return nil }},
	}, 2)
	return nil
}

// ---- saving ---------------------------------------------------------------

func sameState(a, b fsys.Entry) bool { return a.Size == b.Size && a.ModTime.Equal(b.ModTime) }

// editorSave writes the text to the file, or to target (a conflict copy).
// Unless force is set it first checks that the file still is the version
// that was loaded.
func (m *Model) editorSave(force bool, target string, close bool) tea.Cmd {
	ed := m.editor
	if ed.saving {
		return nil
	}
	ed.saving = true
	m.setStatus("saving " + ed.name + " …")
	data, ver, f, dst, disk := ed.content(), ed.ver, ed.fs, ed.path, ed.disk
	if target != "" {
		dst = target
	}
	bk := syncer.NewBackup(m.cfg.BackupRoot(), time.Now())
	root, keep := m.cfg.BackupRoot(), m.cfg.SyncBackups
	return func() tea.Msg {
		res := editorSavedMsg{ed: ed, ver: ver, target: target, close: close}
		cur, err := f.Stat(dst)
		exists := err == nil
		if target == "" && !force {
			switch {
			case !exists:
				res.conflict = "was deleted since you opened it"
				return res
			case !sameState(cur, disk):
				res.conflict = "was changed since you opened it"
				return res
			}
		}
		if exists && f.IsRemote() {
			if err := bk.Save(context.Background(), f, dst, "server", f.Base(dst)); err != nil {
				res.err = fmt.Errorf("backup: %w", err)
				return res
			}
			_ = syncer.PruneBackups(root, keep)
			res.note = " (previous server version in backup)"
		}
		w, err := f.Create(dst)
		if err != nil {
			res.err = err
			return res
		}
		_, err = io.WriteString(w, data)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			res.err = err
			return res
		}
		res.entry, res.err = f.Stat(dst)
		return res
	}
}

func (m *Model) onEditorSaved(msg editorSavedMsg) tea.Cmd {
	ed := msg.ed
	ed.saving = false
	if m.editor != ed {
		return nil
	}
	switch {
	case msg.err != nil:
		m.setErr(fmt.Errorf("saving %s: %w", ed.name, msg.err))
		return nil
	case msg.conflict != "":
		return m.editorConflictMenu(msg.conflict, msg.close)
	case msg.target != "":
		// Your version is in the conflict copy. The editor now shows the
		// current version of the file.
		m.editor = nil
		m.mode = modeNormal
		m.setStatus("your version is saved as " + ed.fs.Base(msg.target) + ", showing the current file")
		return tea.Batch(loadEditor(ed.fs, ed.path), m.reload(m.active))
	}
	ed.disk, ed.savedVer = msg.entry, msg.ver
	m.setStatus(fmt.Sprintf("saved %s %s%s", ed.name, time.Now().Format("15:04:05"), msg.note))
	if m.isConfigFile(ed.fs, ed.path) {
		m.reloadSettings()
	}
	if msg.close {
		return m.leaveEditor()
	}
	return nil
}

func (m *Model) editorConflictMenu(reason string, close bool) tea.Cmd {
	ed := m.editor
	dir := ed.fs.Dir(ed.path)
	copyPath := ed.fs.Join(dir, syncer.ConflictName(ed.name, time.Now()))
	m.openMenu(ed.name+" "+reason+". Nothing was saved.", []menuItem{
		{key: "o", label: "Overwrite it with my version" + map[bool]string{true: " (the server version goes to the backup)", false: ""}[ed.fs.IsRemote()],
			run: func(m *Model) tea.Cmd { return m.editorSave(true, "", close) }},
		{key: "k", label: "Keep it, save my version as " + path.Base(strings.ReplaceAll(copyPath, `\`, "/")),
			run: func(m *Model) tea.Cmd { return m.editorSave(true, copyPath, false) }},
		{key: "d", label: "Show differences (- mine, + current file)", keep: true,
			run: func(m *Model) tea.Cmd { return m.editorDiff() }},
		{key: "esc", label: "Back to editing", run: func(m *Model) tea.Cmd { return nil }},
	}, 3)
	return nil
}

func (m *Model) editorDiff() tea.Cmd {
	ed := m.editor
	id := "editordiff:" + ed.path
	m.viewer = &viewer{path: id, name: "diff " + ed.name, loading: true, match: -1}
	m.viewerReturn = modeMenu
	m.mode = modeViewer
	f, p, mine, max := ed.fs, ed.path, ed.content(), m.cfg.ViewerMaxBytes
	return func() tea.Msg {
		cur := ""
		if st, err := f.Stat(p); err == nil {
			var cerr error
			if cur, _, cerr = readAll(f, p, st.Size, max); cerr != nil {
				return viewLoadedMsg{path: id, err: cerr}
			}
		}
		doc := diffDocument(f.Base(p), mine, cur, false)
		doc.Kind = "- mine  + current file"
		return viewLoadedMsg{path: id, doc: doc}
	}
}

// ---- view -----------------------------------------------------------------

var (
	editorCursor = lipgloss.NewStyle().Reverse(true)
	editorSel    = lipgloss.NewStyle().Background(cursorBgActive)
)

func (ed *textEditor) gutterWidth() int { return len(strconv.Itoa(len(ed.lines))) + 1 }

// editorTextW is the width of the text area of the editor.
func (m *Model) editorTextW() int { return max(m.width-m.editor.gutterWidth()-1, 10) }

// editorVertical moves the cursor d lines, or d screen rows when lines wrap.
func (m *Model) editorVertical(d, textW int) {
	if m.wrap {
		m.editor.verticalWrap(d, textW)
	} else {
		m.editor.vertical(d)
	}
}

// scrollTo keeps the cursor inside the visible area.
func (ed *textEditor) scrollTo(rows, textW int) {
	if ed.row < ed.top {
		ed.top = ed.row
	}
	if ed.row >= ed.top+rows {
		ed.top = ed.row - rows + 1
	}
	ed.topSeg = 0
	cx := ed.displayCol(ed.row, ed.col)
	if cx < ed.left {
		ed.left = cx
	}
	if cx >= ed.left+textW {
		ed.left = cx - textW + 1
	}
}

func (ed *textEditor) inSelection(r, c int) bool {
	r1, c1, r2, c2, ok := ed.selection()
	if !ok {
		return false
	}
	if r < r1 || r > r2 {
		return false
	}
	if r == r1 && c < c1 {
		return false
	}
	if r == r2 && c >= c2 {
		return false
	}
	return true
}

func (ed *textEditor) renderLine(r, textW int) string {
	var c cells
	line := ed.runes(r)
	dc := 0
	end := ed.left + textW
	for i, ch := range line {
		w := runeWidth(ch, dc)
		if dc+w <= ed.left {
			dc += w
			continue
		}
		if dc >= end {
			break
		}
		cell := string(ch)
		if ch == '\t' || dc < ed.left || dc+w > end || unicode.IsControl(ch) {
			vis := min(dc+w, end) - max(dc, ed.left)
			cell = strings.Repeat(" ", vis)
		}
		c.put(ed.cellKind(r, i), cell)
		dc += w
	}
	if dc < end && dc >= ed.left {
		switch {
		case r == ed.row && ed.col == len(line):
			c.put(2, " ")
		case ed.breakSelected(r):
			c.put(1, " ") // the line break is selected
		}
	}
	return c.String()
}

func (m *Model) renderEditor(h int) string {
	ed, w := m.editor, m.width
	rows := max(h-3, 1)
	gw := ed.gutterWidth()
	textW := m.editorTextW()
	if m.wrap {
		ed.scrollWrap(rows, textW)
	} else {
		ed.scrollTo(rows, textW)
	}

	mark := ""
	if ed.dirty() {
		mark = " [modified]"
	}
	where := ed.fs.Label() + ":" + ed.path
	nl := "LF"
	if ed.crlf {
		nl = "CRLF"
	}
	pos := fmt.Sprintf("  line %d/%d  col %d  %s", ed.row+1, len(ed.lines), ed.displayCol(ed.row, ed.col)+1, nl)
	title := "Edit " + truncLeft(where, max(w-ansi.StringWidth(pos)-len(mark)-6, 10)) + mark
	title = padRight(title, max(w-ansi.StringWidth(pos), 0)) + pos
	var b strings.Builder
	b.WriteString(titleStyle.Render(ansi.Truncate(title, w, "…")) + "\n")
	r, k := ed.top, ed.topSeg // k: screen row of line r when lines wrap
	var segs []seg
	for i := 0; i < rows; i++ {
		if r >= len(ed.lines) {
			b.WriteString(dimStyle.Render(padRight("~", gw)) + "\n")
			continue
		}
		num := strconv.Itoa(r + 1)
		if !m.wrap {
			b.WriteString(dimStyle.Render(strings.Repeat(" ", gw-1-len(num))+num) + " " + ed.renderLine(r, textW) + "\n")
			r++
			continue
		}
		if segs == nil {
			segs = ed.segs(r, textW)
		}
		if k > 0 {
			num = ""
		}
		b.WriteString(dimStyle.Render(strings.Repeat(" ", gw-1-len(num))+num) + " " + ed.renderSeg(r, segs, k) + "\n")
		if k++; k >= len(segs) {
			r, k, segs = r+1, 0, nil
		}
	}
	status := ansi.Truncate(m.status, w, "…")
	if m.statusErr {
		status = errStyle.Render(status)
	} else {
		status = okStyle.Render(status)
	}
	b.WriteString(status + "\n")
	if ed.rep != nil {
		b.WriteString(hints(w, "y Enter", "replace", "n", "skip", "a", "all remaining", "Esc q", "stop"))
		return b.String()
	}
	keys := []string{"Ctrl+s", "save", "Esc", "close", "Shift+arrows", "select", "Ctrl+a", "select all",
		"Ctrl+c/X/V", "copy/cut/paste", "Ctrl+z/Y", "undo/redo", "Ctrl+f", "find"}
	if ed.find != "" { // next/previous only mean something after a search
		keys = append(keys, "Ctrl+↓", "next", "Ctrl+↑", "previous")
	}
	keys = append(keys, "Ctrl+b", "replace")
	if m.wrap {
		keys = append(keys, "Alt+z", "no wrap")
	} else {
		keys = append(keys, "Alt+z", "wrap")
	}
	b.WriteString(hints(w, keys...))
	return b.String()
}

// editorMouse places the cursor on a click, marks text by dragging and
// scrolls with the wheel.
func (m *Model) editorMouse(msg tea.MouseMsg, wheel int) {
	ed := m.editor
	if wheel != 0 {
		m.editorVertical(wheel, m.editorTextW())
		ed.sel = false
		return
	}
	switch msg.Action {
	case tea.MouseActionRelease:
		ed.dragging = false
		return
	case tea.MouseActionMotion:
		if !ed.dragging {
			return
		}
	case tea.MouseActionPress:
		if msg.Button != tea.MouseButtonLeft {
			return
		}
	}
	r := min(max(ed.top+msg.Y-1, 0), len(ed.lines)-1)
	c := ed.colAt(r, max(msg.X-ed.gutterWidth()+ed.left, 0))
	if m.wrap {
		r, c = ed.posAt(max(msg.Y-1, 0), max(msg.X-ed.gutterWidth(), 0), m.editorTextW())
	}
	if msg.Action == tea.MouseActionPress {
		if msg.Y < 1 {
			return
		}
		ed.startMove(msg.Shift)
		if !msg.Shift { // a drag marks from here
			ed.sel, ed.srow, ed.scol = true, r, c
		}
		ed.dragging = true
	}
	ed.row, ed.col = r, c
	ed.goal = -1
}

// copyText puts text on the system clipboard and keeps a copy for systems
// without one (a Linux server without X).
func (m *Model) copyText(text string) {
	m.clip = text
	_ = m.clipWrite(text)
}

func (m *Model) pasteText() string {
	if text, err := m.clipRead(); err == nil && text != "" && text != string(clipMarker) {
		return text
	}
	return m.clip
}
