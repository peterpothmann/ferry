package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"ferry/internal/transfer"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Copy and move run in the background. The panes stay usable, several
// transfers can run at once, the status line shows their progress and T
// lists them with a bar each and cancels one with x. Quitting with running
// transfers asks first, because it cancels them.

type transferState struct {
	id       int
	job      transfer.Job
	srcPane  int // -1: the source is the file clipboard
	from     string
	ch       chan tea.Msg
	cancel   context.CancelFunc
	start    time.Time
	progress transfer.Progress
	stopping bool
	paused   bool  // the connection broke, it goes on after the reconnect
	pauseErr error // what broke it off
}

func (x *transferState) verb() string {
	if x.job.Move {
		return "move"
	}
	return "copy"
}

type (
	progressMsg struct {
		id int
		p  transfer.Progress
	}
	// transferDoneMsg ends transfer id. id 0 is a paste that failed before
	// any transfer started.
	transferDoneMsg struct {
		id  int
		res transfer.Result
	}
)

func (m *Model) xferByID(id int) *transferState {
	for _, x := range m.xfers {
		if x.id == id {
			return x
		}
	}
	return nil
}

func (m *Model) startTransfer(plan transferPlanMsg) tea.Cmd {
	m.xferSeq++
	from := plan.from
	if plan.srcPane >= 0 {
		from = m.location(plan.srcPane)
		// the marks are used up, new marks can be made while it runs
		m.panes[plan.srcPane].selected = map[string]bool{}
	}
	x := &transferState{id: m.xferSeq, job: plan.job, srcPane: plan.srcPane, from: from, start: time.Now()}
	m.xfers = append(m.xfers, x)
	verb := "copying"
	if plan.job.Move {
		verb = "moving"
	}
	m.setStatus(fmt.Sprintf("%s %d item(s) to %s in the background, Ctrl+p shows the progress",
		verb, len(plan.job.Sources), plan.job.Dst.Label()+":"+plan.job.DstDir))
	return m.runTransfer(x)
}

// runTransfer runs x in the background, the first time or again after a
// break of the connection.
func (m *Model) runTransfer(x *transferState) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan tea.Msg, 8)
	x.ch, x.cancel = ch, cancel
	id, job := x.id, x.job
	go func() {
		res := transfer.Run(ctx, job, func(p transfer.Progress) {
			select {
			case ch <- progressMsg{id: id, p: p}:
			default: // UI is busy, drop this update
			}
		})
		ch <- transferDoneMsg{id: id, res: res}
	}()
	return waitFor(ch)
}

func waitFor(ch chan tea.Msg) tea.Cmd { return func() tea.Msg { return <-ch } }

func (m *Model) onProgress(msg progressMsg) tea.Cmd {
	x := m.xferByID(msg.id)
	if x == nil {
		return nil
	}
	x.progress = msg.p
	return waitFor(x.ch)
}

func (m *Model) onTransferDone(msg transferDoneMsg) tea.Cmd {
	x := m.xferByID(msg.id)
	if x != nil && msg.res.Err != nil {
		if ok, cmd := m.stallTransfer(x, msg.res.Err); ok {
			x.progress.File = ""
			return tea.Batch(cmd, m.reload(0), m.reload(1))
		}
	}
	for i, y := range m.xfers {
		if y == x {
			m.xfers = append(m.xfers[:i], m.xfers[i+1:]...)
			break
		}
	}
	if m.xferCursor >= len(m.xfers) {
		m.xferCursor = max(len(m.xfers)-1, 0)
	}
	r := msg.res
	more := ""
	if n := len(m.xfers); n > 0 {
		more = fmt.Sprintf(" · %d transfer(s) still running", n)
	}
	switch {
	case r.Err != nil && x != nil && x.stopping:
		m.setStatus(fmt.Sprintf("cancelled after %d file(s)%s", r.Files, more))
	case r.Err != nil:
		m.setErr(fmt.Errorf("after %d file(s): %w%s", r.Files, r.Err, more))
	default:
		verb := "copied"
		if r.Removed {
			verb = "moved"
		}
		text := fmt.Sprintf("✓ %d file(s), %s %s in %s", r.Files, humanSize(r.Bytes), verb, r.Elapsed.Round(100*time.Millisecond))
		if x != nil {
			text += " to " + x.job.Dst.Label() + ":" + x.job.DstDir
		}
		if len(r.Renamed) > 0 {
			text += fmt.Sprintf(" · %d name(s) adapted for Windows: %s", len(r.Renamed), preview(r.Renamed, 3))
		}
		m.setStatus(text + more)
		if x != nil && x.srcPane < 0 && x.job.Move { // a pasted cut is used up
			m.fclip = nil
		}
	}
	return tea.Batch(m.reload(0), m.reload(1))
}

// xferSummary is the part of the status line for running transfers.
func (m *Model) xferSummary() string {
	if len(m.xfers) == 0 {
		return ""
	}
	var done, total int64
	for _, x := range m.xfers {
		done += x.progress.BytesDone
		total += x.progress.BytesTotal
	}
	pct := ""
	if total > 0 {
		pct = fmt.Sprintf(" %d%%", min(done*100/total, 100))
	}
	if len(m.xfers) == 1 {
		x := m.xfers[0]
		if x.paused {
			return x.verb() + pct + " waits · Ctrl+p"
		}
		return x.verb() + pct + " · Ctrl+p"
	}
	return fmt.Sprintf("%d transfers%s · Ctrl+p", len(m.xfers), pct)
}

// openTransfers shows the list of T.
func (m *Model) openTransfers() tea.Cmd {
	if len(m.xfers) == 0 {
		m.setStatus("no transfer is running")
		return nil
	}
	m.mode = modeTransfer
	m.xferCursor = min(m.xferCursor, len(m.xfers)-1)
	return nil
}

func (m *Model) transferKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc", "ctrl+p":
		m.mode = modeNormal
	case "up", "k":
		if m.xferCursor > 0 {
			m.xferCursor--
		}
	case "down", "j":
		if m.xferCursor < len(m.xfers)-1 {
			m.xferCursor++
		}
	case "x":
		if m.xferCursor < len(m.xfers) {
			x := m.xfers[m.xferCursor]
			if x.paused { // nothing runs, it only waits for the connection
				x.stopping = true
				return m.onTransferDone(transferDoneMsg{id: x.id, res: transfer.Result{Err: x.pauseErr}})
			}
			x.stopping = true
			x.cancel()
			m.setStatus("cancelling …")
		}
	}
	return nil
}

// transferView draws the list of T: one block per transfer with a bar.
func (m *Model) transferView(inner int) string {
	if len(m.xfers) == 0 {
		return titleStyle.Render("Transfers") + "\n" + dimStyle.Render("all transfers have ended") + "\n" +
			hints(inner, "Esc", "close")
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("Transfers (%d)", len(m.xfers))))
	for i, x := range m.xfers {
		b.WriteString("\n" + m.transferBlock(x, inner, i == m.xferCursor && len(m.xfers) > 1))
	}
	b.WriteString("\n" + hints(inner, "↑↓", "choose", "x", "cancel", "Esc", "back (they keep running)"))
	return b.String()
}

func (m *Model) transferBlock(x *transferState, inner int, cur bool) string {
	p := x.progress
	verb := "Copying"
	if x.job.Move {
		verb = "Moving"
	}
	if x.stopping {
		verb = "Cancelling"
	}
	if x.paused {
		verb = "Paused (no connection)"
	}
	speed := ""
	if el := time.Since(x.start).Seconds(); el > 0.5 {
		speed = " · " + humanSize(int64(float64(p.BytesDone)/el)) + "/s"
	}
	frac := 0.0
	if p.BytesTotal > 0 {
		frac = float64(p.BytesDone) / float64(p.BytesTotal)
	}
	frac = min(frac, 1)
	barW := max(inner-6, 10)
	filled := int(frac * float64(barW))
	bar := okStyle.Render(strings.Repeat("█", filled)) + dimStyle.Render(strings.Repeat("░", barW-filled))
	head := fmt.Sprintf("%s %d/%d files · %s / %s%s", verb, p.FilesDone, p.FilesTotal,
		humanSize(p.BytesDone), humanSize(p.BytesTotal), speed)
	if cur {
		head = "▶ " + head
	}
	route := x.from + " → " + x.job.Dst.Label() + ":" + x.job.DstDir
	return ansi.Truncate(head, inner, "…") + "\n" +
		dimStyle.Render(truncLeft(route, inner)) + "\n" +
		dimStyle.Render(truncLeft(p.File, inner)) + "\n" +
		fmt.Sprintf("%s %3.0f%%", bar, frac*100)
}

// quitCmd quits, after a question if transfers are running.
func (m *Model) quitCmd(ask bool) tea.Cmd {
	if n := len(m.xfers); n > 0 {
		m.openConfirm(fmt.Sprintf("%d transfer(s) still running. Quit and cancel them?", n), func(m *Model) tea.Cmd {
			for _, x := range m.xfers {
				x.cancel()
			}
			return tea.Quit
		})
		return nil
	}
	if ask {
		m.openConfirm("Quit ferry?", func(m *Model) tea.Cmd { return tea.Quit })
		return nil
	}
	return tea.Quit
}
