package ui

import (
	"errors"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// On Windows, bubbletea delivers pasted text as single key presses, never as
// one paste event. Pasted into the panes, each character would run as a
// command: "C:\data" opens the run prompt with ':', a line break runs it.
//
// The guard holds a key in the panes for keyWindow. If more keys arrive in
// that time, faster than anyone types, they are pasted text and run nothing.
// The guard collects them until no key came for burstQuiet: one line opens
// the path field with it (a copied path, see pathfield.go), more lines are
// dropped. A held arrow key repeats every 30 ms or so and passes. Several
// identical keys at once are key repeats, not a paste, and run.
//
// Ctrl+v in Windows Terminal pastes instead of sending the key. Ctrl+c on
// files therefore puts clipMarker on the clipboard, a single invisible
// character: pasted, it arrives as one key and pastes the files.

const (
	defaultKeyWindow = 15 * time.Millisecond
	burstQuiet       = 100 * time.Millisecond // keys of a long paste that arrive later
	clipMarker       = '\uE000'               // Unicode private use, never typed
)

type (
	keyFlushMsg struct{ seq int }
	burstEndMsg struct{ seq int }
)

var errPasteIgnored = errors.New("pasted text of several lines ignored, in the panes it would run as commands. Paste into input fields (:) or the editor")

// guardKey takes a key in the panes. It returns the command that decides
// once keyWindow is over.
func (m *Model) guardKey(k tea.KeyMsg) tea.Cmd {
	now := time.Now()
	if now.Before(m.burstUntil) { // the rest of a paste
		m.burstUntil = now.Add(burstQuiet)
		m.burstKeys = append(m.burstKeys, k)
		return m.burstTick()
	}
	m.pendingKeys = append(m.pendingKeys, k)
	if len(m.pendingKeys) > 1 {
		return nil
	}
	m.pendingSeq++
	seq := m.pendingSeq
	return tea.Tick(m.keyWindow, func(time.Time) tea.Msg { return keyFlushMsg{seq: seq} })
}

func (m *Model) onKeyFlush(msg keyFlushMsg) tea.Cmd {
	if msg.seq != m.pendingSeq || len(m.pendingKeys) == 0 {
		return nil
	}
	keys := m.pendingKeys
	m.pendingKeys = nil
	if len(keys) > 1 && !repeats(keys) {
		m.burstUntil = time.Now().Add(burstQuiet)
		m.burstKeys = keys
		return m.burstTick()
	}
	var cmds []tea.Cmd
	for _, k := range keys {
		cmds = append(cmds, m.onKey(k))
		if m.mode != modeNormal { // the key opened a dialog, the rest goes there
			break
		}
	}
	return tea.Batch(cmds...)
}

// burstTick waits for the end of a paste, each key of it starts the wait
// again.
func (m *Model) burstTick() tea.Cmd {
	m.burstSeq++
	seq := m.burstSeq
	return tea.Tick(burstQuiet, func(time.Time) tea.Msg { return burstEndMsg{seq: seq} })
}

// onBurstEnd decides about pasted keys once no more come: one line goes
// into the path field, anything else is dropped.
func (m *Model) onBurstEnd(msg burstEndMsg) tea.Cmd {
	if msg.seq != m.burstSeq {
		return nil
	}
	text := keysText(m.burstKeys)
	m.burstKeys = nil
	if t, ok := pastedPath(text); ok && m.mode == modeNormal {
		return m.openPathField(m.pasteSide(t), t)
	}
	m.setErr(errPasteIgnored)
	return nil
}

// keysText turns pasted keys back into the text.
func keysText(keys []tea.KeyMsg) string {
	var b strings.Builder
	for _, k := range keys {
		switch k.Type {
		case tea.KeyRunes:
			b.WriteString(string(k.Runes))
		case tea.KeySpace:
			b.WriteByte(' ')
		case tea.KeyEnter, tea.KeyCtrlJ:
			b.WriteByte('\n')
		case tea.KeyTab:
			b.WriteByte('\t')
		}
	}
	return b.String()
}

// repeats reports a run of the same non-character key, e.g. ↓ held while
// the system was busy.
func repeats(keys []tea.KeyMsg) bool {
	for _, k := range keys {
		if k.Type == tea.KeyRunes || k.Type == tea.KeyEnter || k.String() != keys[0].String() {
			return false
		}
	}
	return true
}

// isClipMarker reports the key Ctrl+v produces in Windows Terminal after
// Ctrl+c on files.
func isClipMarker(k tea.KeyMsg) bool {
	return k.Type == tea.KeyRunes && len(k.Runes) == 1 && k.Runes[0] == clipMarker
}
