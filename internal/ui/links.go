package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"ferry/internal/autosync"
	"ferry/internal/config"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Links keep a local and a server directory in sync automatically while
// ferry runs. The engine in package autosync does the work. This file has the
// list view (Ctrl+l), creating and changing links, and the status in the main view.

const maxLinkLog = 200

type (
	autoTickMsg    struct{}
	linkPreviewMsg struct {
		link    config.Link
		replace int // index in cfg.Links, -1 = new link
		sum     autosync.Summary
		err     error
	}
)

func newEngine(o Options, events chan autosync.Event) *autosync.Engine {
	cfg := o.Config
	return autosync.New(autosync.Options{
		Host: o.Host, Local: o.Local, Remote: o.Remote, RemoteRunner: o.Runners[1],
		StateDir: cfg.SyncStateDir(), BackupRoot: cfg.BackupRoot(), Keep: cfg.SyncBackups,
		Ignore:         cfg.SyncIgnore,
		LocalInterval:  time.Duration(cfg.WatchLocalSeconds) * time.Second,
		RemoteInterval: time.Duration(cfg.WatchRemoteSeconds) * time.Second,
		Settle:         time.Duration(cfg.WatchSettleSeconds) * time.Second,
		ConfirmOver:    cfg.SyncConfirmOver,
		OnEvent: func(ev autosync.Event) {
			select {
			case events <- ev:
			default: // the log is best effort, the state is read separately
			}
		},
	})
}

// Close stops automatic syncing. Running copies are cancelled, their
// temporary files removed.
func (m *Model) Close() {
	for _, x := range m.xfers {
		x.cancel()
	}
	m.closeShells()
	for _, p := range m.panes {
		if p.sizing != nil {
			p.sizing.cancel()
		}
	}
	if m.engine != nil {
		m.engine.Close()
	}
}

func (m *Model) applyLinks() {
	if m.engine != nil {
		m.engine.Set(m.cfg.LinksFor(m.host))
	}
}

// onAutoTick moves new log lines into the model and reloads panes that show
// a directory the links have just written to.
func (m *Model) onAutoTick() tea.Cmd {
	var reload [2]bool
	states := map[string]autosync.State{}
	for _, s := range m.engine.States() {
		states[s.Link.Name] = s
	}
drain:
	for {
		select {
		case ev := <-m.autoCh:
			m.linkLog = append(m.linkLog, ev)
			s, ok := states[ev.Link]
			if !ok {
				continue
			}
			if ev.WroteLocal && m.inside(0, s.Local) {
				reload[0] = true
			}
			if ev.WroteRemote && m.inside(1, s.Remote) {
				reload[1] = true
			}
		default:
			break drain
		}
	}
	if n := len(m.linkLog); n > maxLinkLog {
		m.linkLog = append([]autosync.Event(nil), m.linkLog[n-maxLinkLog:]...)
	}
	cmds := []tea.Cmd{m.autoTick()}
	for i, r := range reload {
		if r && m.mode == modeNormal {
			cmds = append(cmds, m.reload(i))
		}
	}
	return tea.Batch(cmds...)
}

// inside reports whether pane i shows root or a directory below it.
func (m *Model) inside(i int, root string) bool {
	p := m.panes[i]
	if p.cwd == "" || root == "" {
		return false
	}
	_, ok := p.fs.Rel(root, p.cwd)
	return ok
}

// linkIndices returns the indices in cfg.Links of the links for this host,
// in the order the engine has them.
func (m *Model) linkIndices() []int {
	var out []int
	for i, l := range m.cfg.Links {
		if l.Host == "" || l.Host == m.host {
			out = append(out, i)
		}
	}
	return out
}

func (m *Model) linkStates() map[string]autosync.State {
	out := map[string]autosync.State{}
	if m.engine != nil {
		for _, s := range m.engine.States() {
			out[s.Link.Name] = s
		}
	}
	return out
}

func (m *Model) openLinks() tea.Cmd {
	if m.engine == nil {
		m.setErr(fmt.Errorf("automatic sync is not available here"))
		return nil
	}
	m.linksOpen = true
	m.mode = modeLinks
	if n := len(m.linkIndices()); m.linkCursor >= n {
		m.linkCursor = max(n-1, 0)
	}
	return nil
}

func (m *Model) currentLink() (int, config.Link, bool) {
	idx := m.linkIndices()
	if m.linkCursor < 0 || m.linkCursor >= len(idx) {
		return -1, config.Link{}, false
	}
	i := idx[m.linkCursor]
	return i, m.cfg.Links[i], true
}

func (m *Model) linksKey(k tea.KeyMsg) tea.Cmd {
	n := len(m.linkIndices())
	switch k.String() {
	case "esc", "ctrl+l":
		m.linksOpen = false
		m.mode = modeNormal
		return nil
	case "up", "k":
		if m.linkCursor > 0 {
			m.linkCursor--
		}
		return nil
	case "down", "j":
		if m.linkCursor < n-1 {
			m.linkCursor++
		}
		return nil
	case "n":
		return m.askNewLink()
	}
	i, l, ok := m.currentLink()
	if !ok {
		return nil
	}
	switch k.String() {
	case "enter", "s":
		return m.openLinkCompare(l)
	case " ", "p":
		m.cfg.Links[i].Paused = !l.Paused
		verb := "paused"
		if l.Paused {
			verb = "resumed"
		}
		return m.saveLinks("Link " + l.Name + " " + verb)
	case "a":
		s := m.linkStates()[l.Name]
		if s.Phase != autosync.NeedsOK {
			m.setStatus("link " + l.Name + " does not wait for an OK")
			return nil
		}
		m.engine.Approve(l.Name)
		m.setStatus("link " + l.Name + ": applying")
	case "r":
		m.engine.SyncNow(l.Name)
		m.setStatus("syncing " + l.Name + " now")
	case "t":
		m.askLinkDirection(l, func(m *Model, l config.Link) tea.Cmd { return m.previewLink(l, i) })
	case "x":
		if l.Delete {
			m.cfg.Links[i].Delete = false
			return m.saveLinks("Link " + l.Name + ": deletions are no longer propagated")
		}
		l.Delete = true
		return m.previewLink(l, i)
	case "d", "delete":
		m.openConfirm(fmt.Sprintf("Remove link %q?\nNo file is touched, automatic syncing of these directories stops.", l.Name),
			func(m *Model) tea.Cmd {
				m.cfg.Links = append(m.cfg.Links[:i], m.cfg.Links[i+1:]...)
				if m.linkCursor > 0 && m.linkCursor >= len(m.linkIndices()) {
					m.linkCursor--
				}
				return m.saveLinks("Link removed: " + l.Name)
			})
	}
	return nil
}

func (m *Model) saveLinks(msg string) tea.Cmd {
	if err := m.cfg.Save(); err != nil {
		m.setErr(fmt.Errorf("saving the config: %w", err))
		return nil
	}
	m.applyLinks()
	m.setStatus(msg)
	return nil
}

// askNewLink links the two current directories.
func (m *Model) askNewLink() tea.Cmd {
	local, remote := m.panes[0].cwd, m.panes[1].cwd
	if local == "" || remote == "" {
		return nil
	}
	if err := m.linkOverlap(local, remote, -1); err != nil {
		m.setErr(err)
		return nil
	}
	return m.openInput("Link name for  "+local+"  ↔  "+remote, m.panes[1].fs.Base(remote), func(m *Model, name string) tea.Cmd {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		for _, l := range m.cfg.Links {
			if l.Name == name {
				m.setErr(fmt.Errorf("a link named %q exists already", name))
				return nil
			}
		}
		l := config.Link{Name: name, Host: m.host, Local: local, Remote: remote}
		m.askLinkDirection(l, func(m *Model, l config.Link) tea.Cmd {
			m.openMenu("Deletions: a file is deleted on one side", []menuItem{
				{key: "k", label: "keep it on the other side (recommended)", run: func(m *Model) tea.Cmd {
					return m.previewLink(l, -1)
				}},
				{key: "p", label: "delete it on the other side too (a backup is kept)", run: func(m *Model) tea.Cmd {
					l.Delete = true
					return m.previewLink(l, -1)
				}},
			}, -1)
			return nil
		})
		return nil
	})
}

func (m *Model) askLinkDirection(l config.Link, next func(m *Model, l config.Link) tea.Cmd) {
	set := func(d autosync.Direction) func(m *Model) tea.Cmd {
		return func(m *Model) tea.Cmd {
			l.Direction = string(d)
			return next(m, l)
		}
	}
	m.openMenu("Direction of link "+l.Name, []menuItem{
		{key: "u", label: "→  local → server: the server directory mirrors the local one", run: set(autosync.Up)},
		{key: "d", label: "←  server → local: the local directory mirrors the server one", run: set(autosync.Down)},
		{key: "b", label: "↔  both ways: conflicts are reported, never resolved automatically", run: set(autosync.Both)},
	}, -1)
}

// linkOverlap refuses a link whose directories contain, or lie inside, the
// directories of another link: two links would sync the same files.
func (m *Model) linkOverlap(local, remote string, skip int) error {
	nested := func(i int, a, b string) bool {
		f := m.panes[i].fs
		_, ok1 := f.Rel(a, b)
		_, ok2 := f.Rel(b, a)
		return ok1 || ok2
	}
	for _, i := range m.linkIndices() {
		if i == skip {
			continue
		}
		l := m.cfg.Links[i]
		if nested(0, m.expand(0, l.Local), local) || nested(1, m.expand(1, l.Remote), remote) {
			return fmt.Errorf("these directories overlap with link %q, remove it first (Ctrl+l)", l.Name)
		}
	}
	return nil
}

// previewLink shows what the first cycle of l will do before l is saved.
func (m *Model) previewLink(l config.Link, replace int) tea.Cmd {
	m.setStatus("checking what the first sync of " + l.Name + " does …")
	e := m.engine
	return func() tea.Msg {
		sum, err := e.Preview(context.Background(), l)
		return linkPreviewMsg{link: l, replace: replace, sum: sum, err: err}
	}
}

func (m *Model) onLinkPreview(msg linkPreviewMsg) tea.Cmd {
	if msg.err != nil {
		m.setErr(fmt.Errorf("link %s: %w", msg.link.Name, msg.err))
		return nil
	}
	if m.mode != modeLinks && m.mode != modeNormal {
		m.setErr(fmt.Errorf("link %s was not saved, a dialog was open", msg.link.Name))
		return nil
	}
	l, s := msg.link, msg.sum
	d, _ := autosync.ParseDirection(l.Direction)
	del := "deletions kept"
	if l.Delete {
		del = "deletions propagated"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Link %q: %s %s %s  (%s, %s)\n", l.Name, l.Local, d.Arrow(), l.Remote, d.Text(), del)
	switch d {
	case autosync.Up:
		b.WriteString("The server directory will mirror the local one. Changes made on the server are overwritten.\n")
	case autosync.Down:
		b.WriteString("The local directory will mirror the server one. Local changes are overwritten.\n")
	}
	if s.Empty() {
		b.WriteString("Both sides are in sync, the first sync copies nothing.\n")
	} else {
		b.WriteString("The first sync will:\n")
		for _, line := range summaryLines(s) {
			b.WriteString("  " + line + "\n")
		}
	}
	switch {
	case s.LocalGit && s.RemoteGit && d == autosync.Both:
		b.WriteString(errStyle.Render("Both directories are git repositories. Syncing both ways mixes the two: a git pull\n"+
			"on the server would be copied into your local working tree. Better: one direction (t),\n"+
			"and git only on the side the link copies from.") + "\n")
	case s.LocalGit && s.RemoteGit:
		b.WriteString(conflictStyle.Render("Both directories are git repositories. Run git only on the side the link copies from.") + "\n")
	}
	if s.LocalGit || s.RemoteGit {
		b.WriteString("After a branch change the link waits for your OK before it copies anything.\n")
	}
	if n := len(s.Issues); n > 0 {
		b.WriteString("  " + conflictStyle.Render(fmt.Sprintf("%d file(s) left for you to decide", n)) +
			dimStyle.Render(" ("+preview(issueNames(s.Issues), 3)+")") + "\n")
	}
	b.WriteString("Overwritten and deleted files are backed up first in\n  " +
		filepath.Join(m.cfg.BackupRoot(), "auto", l.Name) + "\n")
	b.WriteString("After that ferry syncs automatically while it runs. Start the link?")
	replace := msg.replace
	m.openConfirm(b.String(), func(m *Model) tea.Cmd {
		if replace >= 0 && replace < len(m.cfg.Links) {
			m.cfg.Links[replace] = l
		} else {
			m.cfg.Links = append(m.cfg.Links, l)
			m.linkCursor = len(m.linkIndices()) - 1
		}
		cmd := m.saveLinks("Link " + l.Name + " is syncing")
		if !m.linksOpen {
			return tea.Batch(cmd, m.openLinks())
		}
		return cmd
	})
	return nil
}

// summaryLines describes what a sync does, one styled line per kind.
func summaryLines(s autosync.Summary) []string {
	var out []string
	line := func(n int, text string, st lipgloss.Style) {
		if n > 0 {
			out = append(out, st.Render(fmt.Sprintf("%d %s", n, text)))
		}
	}
	line(s.Upload, "new file(s) to the server", newStyle)
	line(s.Download, "new file(s) to local", newStyle)
	line(s.RenameServer, "file(s) renamed on the server", newStyle)
	line(s.RenameLocal, "local file(s) renamed", newStyle)
	line(s.OverwriteServer, "server file(s) overwritten", changedStyle)
	line(s.OverwriteLocal, "local file(s) overwritten", changedStyle)
	line(s.DeleteServer, "file(s) deleted on the server", deleteStyle)
	line(s.DeleteLocal, "local file(s) deleted", deleteStyle)
	return out
}

func issueNames(is []autosync.Issue) []string {
	var out []string
	for _, i := range is {
		if i.Rel != "" {
			out = append(out, i.Rel)
		} else {
			out = append(out, i.Text)
		}
	}
	return out
}

// openLinkCompare moves both panes to the link and opens the comparison, where
// the user resolves what the link left open.
func (m *Model) openLinkCompare(l config.Link) tea.Cmd {
	s := m.linkStates()[l.Name]
	local, remote := s.Local, s.Remote
	if local == "" || remote == "" {
		m.setErr(fmt.Errorf("link %s: %s", l.Name, s.Err))
		return nil
	}
	cmds := []tea.Cmd{m.load(0, local, ""), m.load(1, remote, "")}
	return tea.Batch(append(cmds, m.openSyncFor(local, remote, modeLinks))...)
}

// ---- view --------------------------------------------------------------

func phaseStyle(s autosync.State) lipgloss.Style {
	switch {
	case s.Phase == autosync.Failed:
		return errStyle
	case s.Phase == autosync.NeedsOK:
		return conflictStyle
	case s.Phase == autosync.GitBusy:
		return dimStyle
	case len(s.Issues) > 0:
		return conflictStyle
	case s.Phase == autosync.Paused, s.Phase == autosync.Locked, s.Phase == autosync.Held:
		return dimStyle
	}
	return okStyle
}

func linkStateText(s autosync.State) string {
	t := s.Phase.String()
	if s.Phase == autosync.Idle && !s.LastSync.IsZero() {
		t = "ok " + s.LastSync.Format("15:04:05")
	}
	if s.Waiting > 0 {
		t += fmt.Sprintf(" · %d waiting", s.Waiting)
	}
	if n := len(s.Issues); n > 0 {
		t += fmt.Sprintf(" · %d open", n)
	}
	return t
}

// linkBadge tells, in the title line of pane i, what the link of its
// directory does right now: copying a file, waiting for files to stop
// changing, checking, done. Empty when the directory is in no link.
//
// When the other pane is outside the directory the link pairs with this
// one, "↔ <that directory>" follows, so it is clear where the files go:
// files in another local directory are not synced.
func (m *Model) linkBadge(i int) string {
	if m.engine == nil {
		return ""
	}
	for _, s := range m.engine.States() {
		root, other := s.Local, s.Remote
		if i == 1 {
			root, other = s.Remote, s.Local
		}
		if !m.inside(i, root) {
			continue
		}
		pairHint := ""
		if !m.inside(1-i, other) {
			pairHint = " ↔ " + truncLeft(other, 20)
		}
		name := "⇅ " + s.Link.Name
		var text string
		style := dimStyle
		switch {
		case s.Phase == autosync.Failed:
			text, style = name+": error (Ctrl+l)", errStyle
		case s.Phase == autosync.NeedsOK:
			text, style = name+" waits for your OK (Ctrl+l)", conflictStyle
		case s.Phase == autosync.Paused:
			text = name + " paused"
		case s.Copying != "":
			text, style = name+": "+s.Copying+" …", selStyle
		case s.Waiting > 0:
			text, style = fmt.Sprintf("%s: %d change(s) settling", name, s.Waiting), selStyle
		case s.Phase == autosync.Syncing:
			text = name + ": checking …"
		case s.Phase != autosync.Idle:
			text = name + ": " + s.Phase.String()
		case len(s.Issues) > 0:
			text, style = fmt.Sprintf("%s: %d open (Ctrl+l)", name, len(s.Issues)), conflictStyle
		case !s.LastSync.IsZero():
			text, style = name+" ✓ "+s.LastSync.Format("15:04"), okStyle
		default:
			text = name
		}
		if pairHint != "" {
			return style.Render(text) + conflictStyle.Render(pairHint)
		}
		return style.Render(text)
	}
	return ""
}

// linkWay is shown in the title line of pane i when the other pane is inside
// a link and pane i is outside the directory the link pairs it with: the
// next directory to open on the way there, and that = jumps there.
func (m *Model) linkWay(i int) string {
	p := m.panes[i]
	if m.engine == nil || p.cwd == "" {
		return ""
	}
	for _, s := range m.engine.States() {
		roots := [2]string{s.Local, s.Remote}
		if m.inside(i, roots[i]) || !m.inside(1-i, roots[1-i]) {
			continue
		}
		o := m.panes[1-i]
		rel, _ := o.fs.Rel(roots[1-i], o.cwd)
		target := p.fs.JoinParts(roots[i], rel)
		step := ""
		if down, ok := p.fs.Rel(p.cwd, target); ok && len(down) > 0 {
			step = "next " + down[0] + "/ · "
		} else if !p.atRoot() {
			step = "next .. · "
		}
		return conflictStyle.Render("⇅ " + s.Link.Name + ": " + step + "= jumps there")
	}
	return ""
}

// paneBadge is the right part of the title line of pane i.
func (m *Model) paneBadge(i int) string {
	if b := m.linkBadge(i); b != "" {
		return b
	}
	return m.linkWay(i)
}

// linkSummary is the short status of all links for the main view.
func (m *Model) linkSummary() string {
	if m.engine == nil {
		return ""
	}
	states := m.engine.States()
	if len(states) == 0 {
		return ""
	}
	var failed, open, active, waitOK int
	for _, s := range states {
		switch {
		case s.Phase == autosync.Failed:
			failed++
		case s.Phase == autosync.NeedsOK:
			waitOK++
		case s.Phase != autosync.Paused:
			active++
		}
		open += len(s.Issues)
	}
	switch {
	case failed > 0:
		return errStyle.Render(fmt.Sprintf("⇅ %d link error(s)", failed))
	case waitOK > 0:
		return conflictStyle.Render(fmt.Sprintf("⇅ %d link(s) wait for your OK (Ctrl+l)", waitOK))
	case open > 0:
		return conflictStyle.Render(fmt.Sprintf("⇅ %d open", open))
	}
	return okStyle.Render(fmt.Sprintf("⇅ %d link(s)", active))
}

func (m *Model) renderLinks(h int) string {
	w := m.width
	var b strings.Builder
	title := "Sync links  ·  " + m.panes[1].fs.Label()
	b.WriteString(titleStyle.Render(padRight(ansi.Truncate(title, w, "…"), w)) + "\n")
	idx := m.linkIndices()
	states := m.linkStates()

	const nameW, stateW = 16, 24
	listRows := min(max(len(idx), 1), max(h/3, 3))
	start := 0
	if m.linkCursor >= listRows {
		start = m.linkCursor - listRows + 1
	}
	for r := 0; r < listRows; r++ {
		li := start + r
		if li >= len(idx) {
			if li == 0 {
				b.WriteString(dimStyle.Render("No links yet. Open the two directories in the panes, then press n here.") + "\n")
			} else {
				b.WriteString("\n")
			}
			continue
		}
		l := m.cfg.Links[idx[li]]
		s := states[l.Name]
		arrow := "?"
		if d, err := autosync.ParseDirection(l.Direction); err == nil {
			arrow = d.Arrow()
		}
		if l.Delete {
			arrow += "x"
		}
		pathW := max(w-nameW-stateW-8, 10)
		paths := truncLeft(l.Local, pathW/2) + "  " + arrow + "  " + truncLeft(l.Remote, pathW/2)
		line := padRight(ansi.Truncate(l.Name, nameW, "…"), nameW) + " " +
			padRight(arrow, 3) + " " +
			phaseStyle(s).Render(padRight(ansi.Truncate(linkStateText(s), stateW, "…"), stateW)) + " " + paths
		line = padRight(ansi.Truncate(line, w, "…"), w)
		if li == m.linkCursor {
			line = lipgloss.NewStyle().Background(cursorBgActive).Render(ansi.Strip(line))
		}
		b.WriteString(line + "\n")
	}

	// details of the selected link, then its recent activity
	rest := h - 1 - listRows - 3
	var detail []string
	if _, l, ok := m.currentLink(); ok {
		s := states[l.Name]
		detail = append(detail, titleStyle.Render(l.Name))
		if s.Err != "" {
			detail = append(detail, errStyle.Render(s.Err))
		}
		if s.Phase == autosync.NeedsOK {
			detail = append(detail, conflictStyle.Render("Waits for your OK: "+s.Reason+". The next sync would:"))
			for _, line := range summaryLines(s.Pending) {
				detail = append(detail, "  "+line)
			}
			detail = append(detail, dimStyle.Render("a applies it (backups are kept), Enter compares file by file, Space pauses the link."))
		}
		for _, is := range s.Issues {
			text := is.Text
			if is.Rel != "" {
				text = is.Rel + ": " + is.Text
			}
			detail = append(detail, conflictStyle.Render("! ")+text)
		}
		if len(s.Issues) > 0 {
			detail = append(detail, dimStyle.Render("Enter opens the comparison, where you decide these files."))
		}
		var log []string
		for i := len(m.linkLog) - 1; i >= 0; i-- {
			ev := m.linkLog[i]
			if ev.Link != l.Name {
				continue
			}
			text := dimStyle.Render(ev.Time.Format("15:04:05")) + " " + ev.Text
			if ev.Err {
				text = dimStyle.Render(ev.Time.Format("15:04:05")) + " " + errStyle.Render(ev.Text)
			}
			log = append(log, text)
		}
		if len(log) > 0 {
			detail = append(detail, "", dimStyle.Render("recent activity, newest first"))
			detail = append(detail, log...)
		}
	}
	b.WriteString("\n")
	for r := 0; r < rest; r++ {
		if r < len(detail) {
			b.WriteString(ansi.Truncate(detail[r], w, "…"))
		}
		b.WriteString("\n")
	}
	status := ansi.Truncate(m.status, w, "…")
	if m.statusErr {
		status = errStyle.Render(status)
	} else {
		status = okStyle.Render(status)
	}
	b.WriteString(status + "\n")
	b.WriteString(hints(w, "n", "new link (current directories)", "a", "apply after OK", "Enter", "compare", "Space", "pause",
		"t", "direction", "x", "deletions on/off", "r", "sync now", "d", "remove", "Esc", "close"))
	return b.String()
}
