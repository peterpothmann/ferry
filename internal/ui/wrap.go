package ui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// Long lines in the viewer and the editor either run off to the right (←→
// scroll sideways) or wrap onto the next screen rows. w in the viewer and
// Alt+z in both switch, wrap = true in the config wraps from the start.
// Lines break after a space where possible, otherwise inside a word. The
// line number stands only on the first row of a line.

// toggleWrap switches wrapping for the viewer and the editor.
func (m *Model) toggleWrap() {
	m.wrap = !m.wrap
	m.syncWrap()
	if v := m.viewer; v != nil {
		v.sub = 0
		v.scroll(0, m.height)
	}
	if ed := m.editor; ed != nil {
		ed.goal, ed.topSeg = -1, 0
	}
	if m.wrap {
		m.setStatus("long lines wrap · w or Alt+z: one row per line again")
	} else {
		m.setStatus("one row per line, ←→ scroll sideways · w or Alt+z wraps")
	}
}

// syncWrap gives every viewer the terminal width it wraps at, 0 = no
// wrapping.
func (m *Model) syncWrap() {
	w := 0
	if m.wrap {
		w = m.width
	}
	if m.viewer != nil {
		m.viewer.wrapW = w
	}
	for _, v := range m.tabs {
		v.wrapW = w
	}
}

// wrapStarts returns the column each screen row of s starts at when s
// wraps at w columns. A row ends after its last space if it has one. A
// space that does not fit any more is dropped at the row end.
func wrapStarts(s string, w int) []int {
	starts := []int{0}
	if w < 1 {
		return starts
	}
	col, start, brk := 0, 0, -1 // brk: column after the last space of the row
	for _, r := range s {
		cw := 1
		if r >= 0x80 {
			cw = ansi.StringWidth(string(r))
		}
		if col+cw-start > w && col > start {
			switch {
			case r == ' ':
				start = col + cw
			case brk > start:
				start = brk
			default:
				start = col
			}
			starts = append(starts, start)
			brk = -1
			for col+cw-start > w && col > start { // a wide rune after a long word
				start = col
				starts = append(starts, start)
			}
			if r == ' ' {
				col += cw
				continue
			}
		}
		col += cw
		if r == ' ' {
			brk = col
		}
	}
	if n := len(starts); n > 1 && starts[n-1] >= col { // nothing after the dropped space
		starts = starts[:n-1]
	}
	return starts
}

// ---- viewer ----------------------------------------------------------------

// gutter is the width of the line numbers and the bar after them.
func (v *viewer) gutter() int { return len(fmt.Sprint(len(v.doc.Lines))) + 3 }

func (v *viewer) textWidth() int { return max(v.wrapW-v.gutter(), 10) }

// rowStarts returns the columns the screen rows of line idx start at.
func (v *viewer) rowStarts(idx int) []int {
	if v.wrapW == 0 {
		return []int{0}
	}
	return wrapStarts(v.doc.Plain[idx], v.textWidth())
}

func (v *viewer) rowsOf(idx int) int {
	if v.wrapW == 0 {
		return 1
	}
	return len(v.rowStarts(idx))
}

// endPos is the top position that shows the last row at the bottom.
func (v *viewer) endPos(h int) (y, sub int) {
	if v.wrapW == 0 {
		return v.maxY(h), 0
	}
	need := v.bodyHeight(h)
	for y := len(v.doc.Lines) - 1; y >= 0; y-- {
		r := v.rowsOf(y)
		if r >= need {
			return y, r - need
		}
		need -= r
	}
	return 0, 0
}

func (v *viewer) atEnd(h int) bool {
	y, sub := v.endPos(h)
	return v.y > y || v.y == y && v.sub >= sub
}

func (v *viewer) toEnd(h int) { v.y, v.sub = v.endPos(h) }

// moveRows moves the top of the view by d screen rows, without a limit at
// the end, see scroll.
func (v *viewer) moveRows(d int) {
	for d > 0 && v.y < len(v.doc.Lines) {
		n := v.rowsOf(v.y)
		if v.sub+d < n {
			v.sub += d
			return
		}
		d -= n - v.sub
		v.y, v.sub = v.y+1, 0
	}
	for d < 0 {
		if v.sub >= -d {
			v.sub += d
			return
		}
		d += v.sub + 1
		if v.y == 0 {
			v.sub = 0
			return
		}
		v.y--
		v.sub = v.rowsOf(v.y) - 1
	}
}

// lineAt is the line on screen row row of the text, 0 = first.
func (v *viewer) lineAt(row int) int {
	if v.wrapW == 0 || row < 0 {
		return v.clampLine(v.y + row)
	}
	y, sub := v.y, v.sub
	for y < len(v.doc.Lines) {
		rest := v.rowsOf(y) - sub
		if row < rest {
			return y
		}
		row -= rest
		y, sub = y+1, 0
	}
	return v.clampLine(y)
}

// showLine scrolls until all of line idx is in view, or its last rows if
// it is higher than the view.
func (v *viewer) showLine(idx, h int) {
	body := v.bodyHeight(h)
	if idx < v.y || idx == v.y && v.sub > 0 {
		v.y, v.sub = idx, 0
		return
	}
	rows := v.rowsOf(v.y) - v.sub
	for l := v.y + 1; l <= idx && rows <= body; l++ {
		rows += v.rowsOf(l)
	}
	if rows > body {
		v.y, v.sub = idx, v.rowsOf(idx)-1
		v.moveRows(-(body - 1))
	}
}

// screenRow is one row of the viewer text: columns a to b of line idx.
type screenRow struct {
	idx, k int // line, and its row: 0 = first
	a, b   int
}

// screenRows lists the rows the viewer shows, idx = -1 after the end.
func (v *viewer) screenRows(body, textW int) []screenRow {
	rows := make([]screenRow, 0, body)
	idx, sub := v.y, v.sub
	for len(rows) < body {
		if idx >= len(v.doc.Lines) {
			rows = append(rows, screenRow{idx: -1})
			continue
		}
		if v.wrapW == 0 {
			rows = append(rows, screenRow{idx: idx, a: v.x, b: v.x + textW})
			idx++
			continue
		}
		starts := wrapStarts(v.doc.Plain[idx], textW)
		for k := sub; k < len(starts) && len(rows) < body; k++ {
			b := starts[k] + textW
			if k+1 < len(starts) {
				b = min(b, starts[k+1])
			}
			rows = append(rows, screenRow{idx: idx, k: k, a: starts[k], b: b})
		}
		idx, sub = idx+1, 0
	}
	return rows
}

// ---- editor ----------------------------------------------------------------

// seg is where a screen row of an editor line starts: rune index and
// display column.
type seg struct{ i, dc int }

// segs splits line r into screen rows of at most w columns. A row ends
// after its last space if it has one. The end of the line counts as one
// more cell, the cursor stands there.
func (ed *textEditor) segs(r, w int) []seg {
	line := ed.runes(r)
	out := []seg{{0, 0}}
	start, brk := seg{0, 0}, seg{-1, 0}
	dc := 0
	for i := 0; i <= len(line); i++ {
		cw := 1
		if i < len(line) {
			cw = runeWidth(line[i], dc)
		}
		for dc+cw-start.dc > w && i > start.i {
			if brk.i > start.i && (i == len(line) || line[i] != ' ') {
				start = brk
			} else {
				start = seg{i, dc}
			}
			brk.i = -1
			out = append(out, start)
		}
		dc += cw
		if i < len(line) && line[i] == ' ' {
			brk = seg{i + 1, dc}
		}
	}
	return out
}

// segOf is the row of segs that column col is on.
func segOf(segs []seg, col int) int {
	k := 0
	for k+1 < len(segs) && segs[k+1].i <= col {
		k++
	}
	return k
}

// colInSeg is the column x cells into row k of line r.
func (ed *textEditor) colInSeg(r int, segs []seg, k, x int) int {
	line := ed.runes(r)
	end := len(line)
	if k+1 < len(segs) {
		end = segs[k+1].i - 1 // the next row starts at segs[k+1]
	}
	dc := segs[k].dc
	for i := segs[k].i; i < end; i++ {
		cw := runeWidth(line[i], dc)
		if dc+cw > segs[k].dc+x {
			return i
		}
		dc += cw
	}
	return end
}

// verticalWrap moves the cursor d screen rows up or down.
func (ed *textEditor) verticalWrap(d, w int) {
	segs := ed.segs(ed.row, w)
	k := segOf(segs, ed.col)
	if ed.goal < 0 {
		ed.goal = ed.displayCol(ed.row, ed.col) - segs[k].dc
	}
	for ; d < 0; d++ {
		switch {
		case k > 0:
			k--
		case ed.row > 0:
			ed.row--
			segs = ed.segs(ed.row, w)
			k = len(segs) - 1
		}
	}
	for ; d > 0; d-- {
		switch {
		case k < len(segs)-1:
			k++
		case ed.row < len(ed.lines)-1:
			ed.row++
			segs = ed.segs(ed.row, w)
			k = 0
		}
	}
	ed.col = ed.colInSeg(ed.row, segs, k, ed.goal)
}

// scrollWrap keeps the cursor inside the visible rows when lines wrap.
func (ed *textEditor) scrollWrap(rows, w int) {
	ed.left = 0
	ed.top = min(ed.top, len(ed.lines)-1)
	ed.topSeg = min(ed.topSeg, len(ed.segs(ed.top, w))-1)
	k := segOf(ed.segs(ed.row, w), ed.col)
	if ed.row < ed.top || ed.row == ed.top && k < ed.topSeg {
		ed.top, ed.topSeg = ed.row, k
		return
	}
	if ed.row-ed.top < rows {
		d := k - ed.topSeg
		for r := ed.top; r < ed.row; r++ {
			d += len(ed.segs(r, w))
		}
		if d < rows {
			return
		}
	}
	ed.top, ed.topSeg = ed.row, k
	for n := rows - 1; n > 0; { // the cursor row goes to the bottom
		if ed.topSeg >= n {
			ed.topSeg -= n
			return
		}
		n -= ed.topSeg + 1
		if ed.top == 0 {
			ed.topSeg = 0
			return
		}
		ed.top--
		ed.topSeg = len(ed.segs(ed.top, w)) - 1
	}
}

// posAt is the line and column at screen row y (0 = first text row) and
// x cells into the text.
func (ed *textEditor) posAt(y, x, w int) (int, int) {
	r, k := ed.top, ed.topSeg
	for {
		segs := ed.segs(r, w)
		if k+y < len(segs) || r == len(ed.lines)-1 {
			k = min(k+y, len(segs)-1)
			return r, ed.colInSeg(r, segs, k, x)
		}
		y -= len(segs) - k
		r, k = r+1, 0
	}
}

// cells collects the cells of an editor row and styles the runs of
// plain, selected and cursor cells.
type cells struct {
	b, run strings.Builder
	kind   int // 0 plain, 1 selection, 2 cursor
}

func (c *cells) flush() {
	switch c.kind {
	case 1:
		c.b.WriteString(editorSel.Render(c.run.String()))
	case 2:
		c.b.WriteString(editorCursor.Render(c.run.String()))
	default:
		c.b.WriteString(c.run.String())
	}
	c.run.Reset()
}

func (c *cells) put(kind int, s string) {
	if kind != c.kind {
		c.flush()
		c.kind = kind
	}
	c.run.WriteString(s)
}

func (c *cells) String() string {
	c.flush()
	return c.b.String()
}

// cellKind is how the rune at column i of line r is shown.
func (ed *textEditor) cellKind(r, i int) int {
	switch {
	case r == ed.row && i == ed.col:
		return 2
	case ed.inSelection(r, i):
		return 1
	}
	return 0
}

// breakSelected reports whether the line break after line r is marked.
func (ed *textEditor) breakSelected(r int) bool {
	if ed.inSelection(r, len(ed.runes(r))) {
		return true
	}
	r1, _, r2, _, ok := ed.selection()
	return ok && r >= r1 && r < r2
}

// renderSeg draws row k of line r.
func (ed *textEditor) renderSeg(r int, segs []seg, k int) string {
	var c cells
	line := ed.runes(r)
	end := len(line) + 1
	if k+1 < len(segs) {
		end = segs[k+1].i
	}
	dc := segs[k].dc
	for i := segs[k].i; i < end; i++ {
		if i == len(line) { // the cell after the last rune
			switch {
			case r == ed.row && ed.col == len(line):
				c.put(2, " ")
			case ed.breakSelected(r):
				c.put(1, " ")
			}
			break
		}
		ch := line[i]
		cw := runeWidth(ch, dc)
		cell := string(ch)
		if ch == '\t' || unicode.IsControl(ch) {
			cell = strings.Repeat(" ", cw)
		}
		c.put(ed.cellKind(r, i), cell)
		dc += cw
	}
	return c.String()
}
