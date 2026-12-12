// Package ui is the two-pane terminal interface. Pane 0 is always local,
// pane 1 is always remote.
package ui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ferry/internal/autosync"
	"ferry/internal/config"
	"ferry/internal/fsys"
	"ferry/internal/open"
	"ferry/internal/render"
	"ferry/internal/shell"
	"ferry/internal/transfer"
	"ferry/internal/trash"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type mode int

const (
	modeNormal mode = iota
	modeViewer
	modeInput
	modeConfirm
	modeBookmarks
	modeQuickJump
	modeTransfer
	modeHelp
	modeSync
	modeMenu
	modeLinks
	modeJump
	modeEditor
	modeSearch
	modeTrash
	modeJobs
	modeShells
	modePath
)

// Options configures a new Model.
type Options struct {
	Config    *config.Config
	Host      string // SSH alias, scopes bookmarks
	Local     fsys.FS
	Remote    fsys.FS
	LocalDir  string // start directories, empty = cwd / remote home
	RemoteDir string
	// Runners execute ":" commands and the shells (Ctrl+t) for pane 0 and 1.
	// nil disables the feature for that side.
	Runners [2]shell.Runner
	// AutoSync runs the links of the config in the background.
	AutoSync bool
	// LocalOnly shows a local directory on both sides. The right side starts
	// in the current directory, and sync ("s") and links (Ctrl+l) are off.
	LocalOnly bool
	// Link reports breaks of the server connection and logs in again, nil
	// when the connection cannot come back (demo, local).
	Link Link
}

type Model struct {
	cfg       *config.Config
	host      string
	localOnly bool // both panes local, no sync or links
	panes     [2]*pane
	startDirs [2]string
	active    int
	width     int
	height    int
	mode      mode

	status    string
	statusErr bool

	input       textinput.Model
	inputTitle  string
	inputReturn mode
	inputSubmit func(m *Model, value string) tea.Cmd

	confirmText   string
	confirmYes    func(m *Model) tea.Cmd
	confirmReturn mode

	viewerReturn mode // mode after closing the viewer
	syncv        *syncView
	menu         *menuState
	lastClick    clickInfo

	// external editing, see edit.go
	edits        []*editSession
	editSeq      int
	editTicking  bool
	editDir      string
	editDebounce time.Duration
	// replaceable for tests
	tick        func() tea.Cmd
	launch      func(cmd *exec.Cmd, terminal bool) tea.Cmd
	recycle     func(paths []string) error // the recycle bin, replaceable for tests
	canRecycle  func(dir string) bool
	lastTrash   *trashBatch // what Ctrl+z brings back, see trash.go
	trashv      *trashView  // Z, see trashview.go
	jobs        *jobsView   // J, see jobs.go
	jobsTick    func(v *jobsView) tea.Cmd
	openDefault func(path string) error
	explore     func(dir, file string) error // Windows Explorer, file is selected
	path        *pathField                   // g, see pathfield.go
	quota       quotaState                   // mmlsquota on the server, see quota.go

	bmFilter textinput.Model
	bmCursor int

	// built-in editor (E), see editor.go
	editor     *textEditor
	editorLine int     // line to show when the editor opens, from the viewer
	wrap       bool    // long lines wrap in the viewer and the editor, see wrap.go
	editTab    *viewer // the tab the editor was opened from, shown again when it closes
	clip       string  // fallback when the system clipboard is not available
	// system clipboard, replaceable for tests
	clipWrite func(string) error
	clipRead  func() (string, error)

	// "/" jump while typing, see jump.go
	jumpText  string
	jumpStart int
	jumpMiss  bool

	// automatic sync links, see links.go
	engine     *autosync.Engine
	autoCh     chan autosync.Event
	autoTick   func() tea.Cmd // replaceable for tests
	linkLog    []autosync.Event
	linkCursor int
	linksOpen  bool

	// panes follow their directories, see refresh.go
	refreshTick func() tea.Cmd // replaceable for tests
	refreshing  [2]bool        // a listing is being read
	lastRefresh [2]time.Time

	viewer *viewer // shown viewer: a file tab, a diff or command output
	// copy and move in the background, see xfer.go
	xfers      []*transferState
	xferSeq    int
	xferCursor int

	search        *searchState // F, see search.go
	searchContent bool         // F searches the content of files (Tab in the input)
	pendingFind   *pendingFind // o in the content results, see grep.go
	keys          keymap       // [keys] of the config, see keys.go
	fclip         *fileClip    // Ctrl+c / Ctrl+x, see clipfiles.go

	// files open in the viewer, see tabs.go and follow.go
	tabs        []*viewer
	tabSeq      int
	viewTicking bool
	viewTick    func() tea.Cmd // replaceable for tests

	// background shells, see shells.go
	// pasted text on Windows, see pasteguard.go
	keyWindow   time.Duration
	pendingKeys []tea.KeyMsg
	pendingSeq  int
	burstUntil  time.Time
	burstKeys   []tea.KeyMsg // keys of a paste so far, see onBurstEnd
	burstSeq    int

	shells         []*bgShell
	shellSeq       int
	lastShell      int
	shellCursor    int        // t: the chosen tab, len(shells) = "+ new"
	shellKeys      shell.Keys // [shell_keys] of the config
	execAttach     func(a *attachExec, done func(error) tea.Msg) tea.Cmd
	waitShell      func(s *bgShell) tea.Cmd
	attachShellNow func(s *bgShell, keys shell.Keys, bar, title string) (shell.Action, error)
	termOut        io.Writer // the terminal while the shells have it
	labels         labelCache

	// the server connection, see reconnect.go
	link      Link
	offline   *offlineStatus // nil while connected
	execLogin func(c tea.ExecCommand, done tea.ExecCallback) tea.Cmd
	linkWait  func(l Link) tea.Cmd // replaceable for tests

	runners      [2]shell.Runner
	run          *runState
	runSeq       int
	cmdHistory   []string
	histPos      int
	inputHistory bool           // up/down in the input browse cmdHistory
	inputTab     func(m *Model) // what Tab does in the input, nil = nothing
}

type (
	dirLoadedMsg struct {
		pane     int
		path     string
		entries  []fsys.Entry
		err      error
		focus    string
		fallback bool
		open     bool // o in the search results: open the focused file
	}
	transferPlanMsg struct {
		job       transfer.Job
		srcPane   int // -1: the source is not a pane (file clipboard)
		from      string
		conflicts []string
	}
	opDoneMsg struct {
		text   string
		err    error
		reload []int
		focus  string
	}
)

func New(o Options) *Model {
	if o.Config == nil {
		o.Config = config.Default()
	}
	m := &Model{cfg: o.Config, host: o.Host, startDirs: [2]string{o.LocalDir, o.RemoteDir}, runners: o.Runners,
		localOnly: o.LocalOnly, link: o.Link, execLogin: tea.Exec, linkWait: defaultWaitLink}
	m.wrap = o.Config.Wrap
	m.panes[0] = newPane(o.Local, o.Config.ShowHidden)
	m.panes[1] = newPane(o.Remote, o.Config.ShowHidden)
	if problems := m.applySettings(); len(problems) > 0 {
		m.setErr(fmt.Errorf("%s", strings.Join(problems, " · ")))
	}
	for i, p := range m.panes {
		p.sortOf = func(dir string) (string, bool) { return m.sortOf(i, dir) }
	}
	m.editDir = filepath.Join(os.TempDir(), "ferry-edit")
	m.editDebounce = 600 * time.Millisecond
	m.tick = func() tea.Cmd {
		return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return editTickMsg{} })
	}
	m.launch = launchProcess
	m.recycle, m.canRecycle = trash.Recycle, trash.Available
	m.viewTick = defaultViewTick
	m.jobsTick = defaultJobsTick
	m.clipWrite, m.clipRead = clipboard.WriteAll, clipboard.ReadAll
	m.openDefault = open.Default
	m.explore = open.Explorer
	m.execAttach, m.waitShell, m.attachShellNow = execAttach, waitShell, attachShellNow
	m.termOut = os.Stdout
	m.keyWindow = defaultKeyWindow
	m.input = newTextInput()
	m.bmFilter = newTextInput()
	m.bmFilter.Placeholder = "filter …"
	m.autoTick = func() tea.Cmd {
		return tea.Tick(time.Second, func(time.Time) tea.Msg { return autoTickMsg{} })
	}
	m.refreshTick = defaultRefreshTick
	if o.AutoSync && !o.LocalOnly {
		m.autoCh = make(chan autosync.Event, 1024)
		m.engine = newEngine(o, m.autoCh)
	}
	return m
}

func newTextInput() textinput.Model {
	ti := textinput.New()
	ti.Prompt = "> "
	ti.Cursor.SetMode(cursor.CursorStatic)
	return ti
}

func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{tea.SetWindowTitle("ferry " + m.host), m.refreshTick()}
	for i, p := range m.panes {
		dir := m.startDirs[i]
		if dir == "" {
			if i == 0 || m.localOnly {
				dir, _ = os.Getwd()
			} else {
				dir, _ = p.fs.Home()
			}
		}
		cmds = append(cmds, m.load(i, m.expand(i, dir), ""))
	}
	if c := m.emptyOldTrash(); c != nil {
		cmds = append(cmds, c)
	}
	if m.link != nil {
		cmds = append(cmds, m.waitLink())
	}
	if c := m.findKeptShells(); c != nil {
		cmds = append(cmds, c)
	}
	if m.engine != nil {
		m.applyLinks()
		cmds = append(cmds, m.autoTick())
	}
	return tea.Batch(cmds...)
}

// ---- loading -----------------------------------------------------------

func (m *Model) load(i int, dir, focus string) tea.Cmd {
	return m.loadDir(i, dir, focus, false)
}

// loadNearest opens dir, or when it does not exist the nearest directory
// above it that does. = uses it: the matching directory may exist only on
// the other side so far.
func (m *Model) loadNearest(i int, dir, focus string) tea.Cmd {
	return m.loadDir(i, dir, focus, true)
}

func (m *Model) loadDir(i int, dir, focus string, nearest bool) tea.Cmd {
	p := m.panes[i]
	p.loading = true
	f := p.fs
	dir = f.Clean(dir)
	return func() tea.Msg {
		for nearest {
			if e, err := f.Stat(dir); err == nil && e.IsDir {
				break
			}
			up := f.Dir(dir)
			if up == dir {
				break
			}
			dir, focus = up, ""
		}
		es, err := f.ReadDir(dir)
		if err != nil && len(es) > 0 {
			err = nil // partial listing is better than none
		}
		return dirLoadedMsg{pane: i, path: dir, entries: es, err: err, focus: focus}
	}
}

func (m *Model) reload(i int) tea.Cmd {
	p := m.panes[i]
	if p.cwd == "" {
		return nil
	}
	return m.load(i, p.cwd, p.currentName())
}

func (m *Model) onDirLoaded(msg dirLoadedMsg) tea.Cmd {
	p := m.panes[msg.pane]
	p.loading = false
	if msg.err != nil {
		m.setErr(fmt.Errorf("%s: %w", msg.path, msg.err))
		if p.cwd == "" && !msg.fallback { // start directory unusable, go home
			home, err := p.fs.Home()
			if err != nil {
				home = "/"
			}
			cmd := m.load(msg.pane, home, "")
			return func() tea.Msg {
				r := cmd().(dirLoadedMsg)
				r.fallback = true
				return r
			}
		}
		return nil
	}
	if msg.path != p.cwd {
		p.selected = map[string]bool{}
		p.cursor, p.offset, p.anchor = 0, 0, 0
	}
	p.cwd = msg.path
	p.setEntries(msg.entries, msg.focus)
	space := m.fetchSpace(msg.pane)
	if msg.open && m.active == msg.pane && m.mode == modeNormal && p.currentName() == msg.focus {
		return tea.Batch(m.openKey(), space)
	}
	return space
}

// expand resolves "~", quotes, relative paths and, for the remote side,
// backslashes typed out of Windows habit.
func (m *Model) expand(i int, s string) string {
	p := m.panes[i]
	s = strings.Trim(strings.TrimSpace(s), `"'`)
	if p.fs.IsRemote() {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		if home, err := p.fs.Home(); err == nil {
			if rest := strings.TrimLeft(s[1:], `/\`); rest == "" {
				s = home
			} else {
				s = p.fs.Join(home, rest)
			}
		}
	}
	if p.fs.IsWindows() && len(s) == 2 && s[1] == ':' {
		s += `\`
	}
	if !p.fs.IsAbs(s) && p.cwd != "" {
		s = p.fs.Join(p.cwd, s)
	}
	return s
}

func (m *Model) setStatus(s string) { m.status, m.statusErr = s, false }
func (m *Model) setErr(err error)   { m.status, m.statusErr = err.Error(), true }

// ---- update ------------------------------------------------------------

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.syncWrap()
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.syncWrap()
		m.input.Width = msg.Width - 10
		m.bmFilter.Width = msg.Width - 10
		return m, m.markdownResized()
	case dirLoadedMsg:
		return m, m.onDirLoaded(msg)
	case pathListMsg:
		return m, m.onPathList(msg)
	case quotaMsg:
		m.onQuota(msg)
		return m, nil
	case pathGoMsg:
		return m, m.onPathGo(msg)
	case pathExploreMsg:
		return m, m.onPathExplore(msg)
	case viewLoadedMsg:
		switch v := m.viewer; {
		case msg.v != nil:
			if slices.Contains(m.tabs, msg.v) {
				m.onViewLoaded(msg.v, msg)
			}
		case v != nil && v.path == msg.path: // a diff
			v.loading = false
			v.err = msg.err
			v.doc = msg.doc
			v.y, v.sub, v.x = 0, 0, 0
		}
	case viewTickMsg:
		return m, m.onViewTick()
	case viewPolledMsg:
		return m, m.onViewPolled(msg)
	case transferPlanMsg:
		return m, m.onTransferPlan(msg)
	case trashDoneMsg:
		return m, m.onTrashDone(msg)
	case trashListMsg:
		m.onTrashList(msg)
		return m, nil
	case trashRestoredMsg:
		return m, m.onTrashRestored(msg)
	case trashPurgedMsg:
		return m, m.onTrashPurged(msg)
	case linkEventMsg:
		return m, m.onLinkEvent(msg.e)
	case loginDoneMsg:
		m.onLoginDone(msg)
		return m, nil
	case linkCheckMsg:
		return m, m.onLinkCheck(msg)
	case jobsListMsg:
		return m, m.onJobsList(msg)
	case jobsTickMsg:
		return m, m.onJobsTick(msg)
	case jobsDoneMsg:
		return m, m.onJobsDone(msg)
	case jobFileMsg:
		return m, m.onJobFile(msg)
	case sizesMsg:
		m.onSizes(msg)
		return m, nil
	case spaceMsg:
		m.onSpace(msg)
		return m, nil
	case pasteRenamedMsg:
		return m, m.onPasteRenamed(msg)
	case shellStartedMsg:
		return m, m.onShellStarted(msg)
	case shellDetachedMsg:
		return m, m.onShellDetached(msg)
	case shellCwdMsg:
		return m, m.onShellCwd(msg)
	case shellOutputMsg:
		if s := m.shellByID(msg.id); s != nil {
			return m, m.waitShell(s) // watch for the next output and the end
		}
		return m, nil
	case shellEndedMsg:
		return m, m.onShellEnded(msg.id)
	case keptShellsMsg:
		return m, m.onKeptShells(msg)
	case shellBackMsg:
		return m, m.onShellBack(msg)
	case progressMsg:
		return m, m.onProgress(msg)
	case searchBatchMsg:
		return m, m.onSearchBatch(msg)
	case searchDoneMsg:
		m.onSearchDone(msg)
		return m, nil
	case transferDoneMsg:
		return m, m.onTransferDone(msg)
	case opDoneMsg:
		if msg.err != nil {
			m.setErr(msg.err)
		} else if msg.text != "" {
			m.setStatus(msg.text)
		}
		var cmds []tea.Cmd
		for _, i := range msg.reload {
			focus := msg.focus
			if focus == "" {
				focus = m.panes[i].currentName()
			}
			cmds = append(cmds, m.load(i, m.panes[i].cwd, focus))
		}
		return m, tea.Batch(cmds...)
	case runOutputMsg:
		if m.run != nil && msg.id == m.run.id && m.viewer != nil && m.viewer.live {
			m.viewer.appendOutput(msg.data, m.height)
		}
		return m, waitFor(msg.ch) // keep draining, even after the viewer closed
	case runDoneMsg:
		return m, m.onRunDone(msg)
	case syncProgressMsg, syncComparedMsg, syncAppliedMsg:
		return m, m.onSyncMsg(msg)
	case editTickMsg, editorDoneMsg, editOpenedMsg, editUploadedMsg:
		return m, m.onEditMsg(msg)
	case editConflictMsg:
		switch m.mode {
		case modeNormal, modeViewer, modeSync:
			return m, m.onEditMsg(msg)
		}
		if s := m.editAt(msg.id); s != nil { // a dialog is open, ask at the next check
			s.busy = false
		}
	case refreshTickMsg:
		return m, m.onRefreshTick()
	case refreshedMsg:
		m.onRefreshed(msg)
		return m, nil
	case autoTickMsg:
		return m, m.onAutoTick()
	case linkPreviewMsg:
		return m, m.onLinkPreview(msg)
	case editorLoadedMsg:
		return m, m.onEditorLoaded(msg)
	case editorSavedMsg:
		return m, m.onEditorSaved(msg)
	case tea.MouseMsg:
		return m, m.onMouse(msg)
	case shellDoneMsg:
		if msg.err != nil {
			m.setErr(fmt.Errorf("shell: %w", msg.err))
		} else {
			m.setStatus("back from shell")
		}
		return m, tea.Batch(m.reload(0), m.reload(1))
	case tea.KeyMsg:
		if modifierOnly(msg) {
			return m, nil
		}
		if isClipMarker(msg) { // Ctrl+v in Windows Terminal after Ctrl+c on files
			if m.mode == modeNormal {
				return m, m.pasteFiles()
			}
			return m, nil
		}
		if m.mode == modeNormal && m.keyWindow > 0 && !msg.Paste {
			return m, m.guardKey(msg)
		}
		return m, m.onKey(msg)
	case keyFlushMsg:
		return m, m.onKeyFlush(msg)
	case burstEndMsg:
		return m, m.onBurstEnd(msg)
	}
	return m, nil
}

// modifierOnly reports a key event without a character. On Windows,
// bubbletea reports Ctrl, Alt or Caps Lock pressed alone as the character
// NUL, repeated while the key is held. Typed into the editor it would replace
// the marked text before Ctrl+c arrives.
func modifierOnly(k tea.KeyMsg) bool {
	if k.Type != tea.KeyRunes || k.Paste || len(k.Runes) == 0 {
		return false
	}
	for _, r := range k.Runes {
		if r >= 0x20 && r != 0x7f {
			return false
		}
	}
	return true
}

func (m *Model) onKey(k tea.KeyMsg) tea.Cmd {
	// Pasted text would run as a chain of commands (in Windows Terminal a
	// right click pastes). It is only accepted in input fields.
	if k.Paste && m.mode == modeNormal && m.fclip != nil { // Windows Terminal turns Ctrl+v into a paste
		return m.pasteFiles()
	}
	if k.Paste && m.mode == modeNormal { // a copied path: go there
		if t, ok := pastedPath(string(k.Runes)); ok {
			return m.openPathField(m.pasteSide(t), t)
		}
	}
	if k.Paste && m.mode != modeInput && m.mode != modeBookmarks && m.mode != modeJump && m.mode != modeEditor && m.mode != modePath {
		m.setErr(errPasteIgnored)
		return nil
	}
	switch m.mode {
	case modeViewer:
		return m.viewerKey(k)
	case modeSync:
		return m.syncKey(k)
	case modeMenu:
		return m.menuKey(k)
	case modeInput:
		return m.inputKey(k)
	case modeConfirm:
		return m.confirmKey(k)
	case modeBookmarks:
		return m.bookmarksKey(k)
	case modeLinks:
		return m.linksKey(k)
	case modeJump:
		return m.typeJumpKey(k)
	case modePath:
		return m.pathKey(k)
	case modeEditor:
		return m.editorKey(k)
	case modeQuickJump:
		m.mode = modeNormal
		if k.String() == "esc" {
			return nil
		}
		return m.jumpKey(k.String())
	case modeTransfer:
		return m.transferKey(k)
	case modeSearch:
		return m.searchKey(k)
	case modeTrash:
		return m.trashKey(k)
	case modeJobs:
		return m.jobsKey(k)
	case modeShells:
		return m.shellTabsKey(k)
	case modeHelp:
		m.mode = modeNormal
		return nil
	}
	return m.normalKey(k)
}

// paneKey runs the action of default key s in the file panes, see keys.go
// for the translation of configured keys.
func (m *Model) paneKey(s string) tea.Cmd {
	p := m.panes[m.active]
	switch s {
	case "q":
		return m.quitCmd(false)
	case "ctrl+c", "ctrl+x":
		return m.clipFiles(s == "ctrl+x")
	case "ctrl+v":
		return m.pasteFiles()
	case "esc": // first unmark, then ask, so a stray Esc never quits
		if n, _ := p.selectionSize(); n > 0 {
			p.selected = map[string]bool{}
			return nil
		}
		return m.quitCmd(true)
	case "tab", "shift+tab":
		m.active = 1 - m.active
	case "right": // → goes to the right side, ← to the left side
		m.active = 1
	case "left":
		m.active = 0
	case "up", "k":
		p.move(-1)
		p.anchor = p.cursor
	case "down", "j":
		p.move(1)
		p.anchor = p.cursor
	case "shift+up", "shift+down": // extend the selection like in Explorer
		if s == "shift+up" {
			p.move(-1)
		} else {
			p.move(1)
		}
		p.selectRange(p.anchor, p.cursor)
	case "ctrl+a":
		for _, e := range p.entries {
			if e.Name != ".." {
				p.selected[e.Name] = true
			}
		}
	case "pgup":
		p.move(-m.listRows())
	case "pgdown":
		p.move(m.listRows())
	case "home":
		p.cursor = 0
	case "end":
		p.cursor = len(p.entries) - 1
	case "enter", "l":
		e, ok := p.current()
		if !ok {
			return nil
		}
		if e.Name == ".." {
			return m.parent()
		}
		if e.IsDir {
			return m.load(m.active, p.fs.Join(p.cwd, e.Name), "")
		}
		return m.openViewer()
	case "backspace", "h":
		return m.parent()
	case " ": // the cursor stays, ↓ or Shift+↓ goes on
		p.toggle(p.currentName())
	case "insert": // Midnight Commander style: mark and go to the next entry
		p.toggle(p.currentName())
		p.move(1)
	case "y":
		return m.copyPath()
	case "a":
		if n, _ := p.selectionSize(); n > 0 {
			p.selected = map[string]bool{}
		} else {
			for _, e := range p.entries {
				p.toggle(e.Name)
			}
		}
	case "+":
		return m.askGlob()
	case ".":
		p.showHidden = !p.showHidden
		p.rebuild(p.currentName())
	case "ctrl+r":
		if m.retryLink() {
			return nil
		}
		return tea.Batch(m.reload(0), m.reload(1))
	case "c":
		return m.prepareTransfer(false)
	case "m":
		return m.prepareTransfer(true)
	case "o":
		return m.openKey()
	case "p":
		return m.openExternal()
	case "n":
		return m.askMkdir()
	case "f":
		return m.askNewFile()
	case "d", "delete":
		return m.askDelete()
	case "r":
		return m.askRename()
	case "u":
		return m.sortMenu()
	case "ctrl+z":
		return m.undoTrash()
	case "ctrl+d":
		return m.openTrashView()
	case "ctrl+b":
		return m.openJobs()
	case "ctrl+u":
		return m.dirSizes()
	case ",":
		return m.openSettings()
	case "ctrl+p":
		return m.openTransfers()
	case "ctrl+f":
		return m.askSearch()
	case "g":
		return m.openPathField(m.active, "")
	case "~":
		return m.load(m.active, m.expand(m.active, "~"), "")
	case "b":
		m.mode = modeBookmarks
		m.bmCursor = 0
		m.bmFilter.SetValue("")
		return m.bmFilter.Focus()
	case "'":
		m.mode = modeQuickJump
	case "=":
		return m.mirror()
	case ":":
		return m.askRun()
	case "ctrl+t":
		return m.openShell()
	case "ctrl+s":
		return m.toShell()
	case "t":
		return m.openShellTabs()
	case "s", "ctrl+l":
		if m.localOnly {
			m.setErr(fmt.Errorf("sync and links need a server, start ferry with a host (ferry cluster)"))
			return nil
		}
		if s == "s" {
			return m.openSync()
		}
		return m.openLinks()
	case "/":
		m.openJump()
	case "?":
		m.mode = modeHelp
	default:
		if len(s) == 1 && s[0] >= '1' && s[0] <= '9' {
			return m.jumpKey(s)
		}
	}
	return nil
}

func (m *Model) parent() tea.Cmd {
	p := m.panes[m.active]
	if p.atRoot() {
		return nil
	}
	return m.load(m.active, p.fs.Dir(p.cwd), p.fs.Base(p.cwd))
}

func (m *Model) listRows() int { return m.paneHeight() - 4 }

func (m *Model) paneHeight() int {
	h := m.height - 2
	if d := m.dialogView(); d != "" {
		h -= lipgloss.Height(d)
	}
	if h < 5 {
		h = 5
	}
	return h
}

// ---- dialogs -----------------------------------------------------------

func (m *Model) openInput(title, value string, submit func(m *Model, v string) tea.Cmd) tea.Cmd {
	m.inputReturn = m.mode
	if m.inputReturn == modeInput {
		m.inputReturn = modeNormal
	}
	m.mode = modeInput
	m.inputTitle = title
	m.inputSubmit = submit
	m.inputHistory = false
	m.inputTab = nil
	m.input.SetValue(value)
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *Model) inputKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		m.mode = m.inputReturn
		m.input.Blur()
		return nil
	case "enter":
		m.mode = m.inputReturn
		m.input.Blur()
		return m.inputSubmit(m, m.input.Value())
	case "tab":
		if m.inputTab != nil {
			m.inputTab(m)
			return nil
		}
	}
	if m.inputHistory && m.historyKey(k.String()) {
		return nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return cmd
}

func (m *Model) openConfirm(text string, yes func(m *Model) tea.Cmd) {
	m.confirmReturn = m.mode
	if m.confirmReturn == modeConfirm || m.confirmReturn == modeInput {
		m.confirmReturn = modeNormal
	}
	m.mode = modeConfirm
	m.confirmText = text
	m.confirmYes = yes
}

func (m *Model) confirmKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "y", "j", "enter":
		m.mode = m.confirmReturn
		return m.confirmYes(m)
	case "n", "esc", "ctrl+c":
		m.mode = m.confirmReturn
		m.setStatus("cancelled")
	}
	return nil
}

func preview(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:n], ", ") + fmt.Sprintf(" … (+%d)", len(items)-n)
}

func (m *Model) location(i int) string {
	p := m.panes[i]
	return p.fs.Label() + ":" + p.cwd
}

// ---- file operations ---------------------------------------------------

func (m *Model) askMkdir() tea.Cmd {
	i := m.active
	return m.openInput("New directory in "+m.location(i), "", func(m *Model, name string) tea.Cmd {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		p := m.panes[i]
		f, dir := p.fs, p.cwd
		return func() tea.Msg {
			err := f.Mkdir(f.Join(dir, name))
			return opDoneMsg{text: "Directory created: " + name, err: err, reload: []int{i}, focus: name}
		}
	})
}

// askNewFile creates an empty file. It refuses to touch an existing file,
// because Create would truncate it.
func (m *Model) askNewFile() tea.Cmd {
	i := m.active
	return m.openInput("New file in "+m.location(i), "", func(m *Model, name string) tea.Cmd {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		p := m.panes[i]
		f, dir := p.fs, p.cwd
		return func() tea.Msg {
			target := f.Join(dir, name)
			if _, err := f.Lstat(target); err == nil {
				return opDoneMsg{err: fmt.Errorf("%s already exists", name), reload: []int{i}, focus: name}
			}
			w, err := f.Create(target)
			if err == nil {
				err = w.Close()
			}
			return opDoneMsg{text: "File created: " + name, err: err, reload: []int{i}, focus: name}
		}
	})
}

func (m *Model) askRename() tea.Cmd {
	i := m.active
	p := m.panes[i]
	old := p.currentName()
	if old == "" || old == ".." {
		return nil
	}
	return m.openInput("Rename: "+old, old, func(m *Model, name string) tea.Cmd {
		name = strings.TrimSpace(name)
		if name == "" || name == old {
			return nil
		}
		f, dir := p.fs, p.cwd
		return func() tea.Msg {
			err := f.Rename(f.Join(dir, old), f.Join(dir, name))
			return opDoneMsg{text: old + " → " + name, err: err, reload: []int{i}, focus: name}
		}
	})
}

func (m *Model) askGoto() tea.Cmd {
	i := m.active
	return m.openInput("Go to ("+m.panes[i].fs.Label()+")", m.panes[i].cwd, func(m *Model, v string) tea.Cmd {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return m.load(i, m.expand(i, v), "")
	})
}

func (m *Model) askGlob() tea.Cmd {
	i := m.active
	return m.openInput("Select by pattern (e.g. *.nc, run_??.sh)", "", func(m *Model, pat string) tea.Cmd {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			return nil
		}
		p := m.panes[i]
		fold := p.fs.IsWindows()
		if fold {
			pat = strings.ToLower(pat)
		}
		n := 0
		for _, e := range p.entries {
			name := e.Name
			if fold {
				name = strings.ToLower(name)
			}
			if ok, err := pathMatch(pat, name); err != nil {
				m.setErr(err)
				return nil
			} else if ok && e.Name != ".." {
				p.selected[e.Name] = true
				n++
			}
		}
		m.setStatus(fmt.Sprintf("%d entries match %q", n, pat))
		return nil
	})
}

// ---- transfer ----------------------------------------------------------

func (m *Model) prepareTransfer(move bool) tea.Cmd {
	src, dst := m.active, 1-m.active
	sp, dp := m.panes[src], m.panes[dst]
	paths := sp.targets()
	if len(paths) == 0 || dp.cwd == "" {
		return nil
	}
	job := transfer.Job{Src: sp.fs, Dst: dp.fs, Sources: paths, DstDir: dp.cwd, Move: move}
	return func() tea.Msg {
		return transferPlanMsg{job: job, srcPane: src, conflicts: transfer.Conflicts(job)}
	}
}

func (m *Model) onTransferPlan(msg transferPlanMsg) tea.Cmd {
	if len(msg.conflicts) == 0 && !msg.job.Move {
		return m.startTransfer(msg)
	}
	verb := "Copy"
	if msg.job.Move {
		verb = "Move (source is deleted afterwards)"
	}
	from, to := msg.from, msg.job.Dst.Label()+":"+msg.job.DstDir
	if msg.srcPane >= 0 {
		from = m.location(msg.srcPane)
	}
	text := fmt.Sprintf("%s %d item(s)\n  from %s\n  to   %s", verb, len(msg.job.Sources), from, to)
	if len(msg.conflicts) > 0 {
		text += "\n" + errStyle.Render(fmt.Sprintf("%d already exist and will be overwritten: %s",
			len(msg.conflicts), preview(msg.conflicts, 5)))
	}
	m.openConfirm(text, func(m *Model) tea.Cmd { return m.startTransfer(msg) })
	return nil
}

// ---- viewer ------------------------------------------------------------

func (m *Model) viewerKey(k tea.KeyMsg) tea.Cmd {
	v, h := m.viewer, m.height
	if v.tab {
		if cmd, ok := m.tabKey(v, k.String()); ok {
			return cmd
		}
	}
	defer func() {
		if v.atEnd(h) {
			v.newLines = 0
		}
	}()
	switch k.String() {
	case "w", "alt+z":
		m.toggleWrap()
	case "esc":
		if v.live { // closing the output stops the command
			m.run.cancel()
		}
		m.viewer = nil
		m.mode = m.viewerReturn
	case "ctrl+c":
		if v.live {
			m.run.cancel()
		} else if v.sel {
			m.copyLines()
		}
	case "y":
		m.copyLines()
	case "shift+up":
		v.extendMark(-1, h)
	case "shift+down":
		v.extendMark(1, h)
	case "e":
		if v.tab {
			return m.editFromViewer()
		}
	case "up", "k":
		v.scroll(-1, h)
	case "down", "j":
		v.scroll(1, h)
	case "pgup", "b":
		v.scroll(-v.bodyHeight(h), h)
	case "pgdown", " ", "f":
		v.scroll(v.bodyHeight(h), h)
	case "home", "g":
		if v.cut && v.tail { // file larger than the limit: load its start
			v.loading = true
			return loadView(v, m.cfg.ViewerMaxBytes, false, false, m.cfg.ViewerStyle)
		}
		v.y, v.sub = 0, 0
	case "end", "G":
		if v.cut && !v.tail { // file larger than the limit: load its end
			v.loading = true
			return loadView(v, m.cfg.ViewerMaxBytes, true, false, m.cfg.ViewerStyle)
		}
		v.toEnd(h)
	case "left", "h", "shift+left": // with several tabs ← → switch files, see tabKey
		if v.x -= 8; v.x < 0 || v.wrapW > 0 {
			v.x = 0
		}
	case "right", "l", "shift+right":
		if v.wrapW == 0 { // wrapped lines have nothing to the right
			v.x += 8
		}
	case "/", "ctrl+f":
		return m.openInput("Search", v.search, func(m *Model, s string) tea.Cmd {
			v.setSearch(s)
			if v.next(1) {
				v.center(m.height)
			}
			return nil
		})
	case "enter", "n", "ctrl+down": // Enter does nothing without a search
		if v.next(1) {
			v.center(h)
		}
	case "N", "shift+enter", "ctrl+up":
		if v.next(-1) {
			v.center(h)
		}
	case "m":
		if render.IsMarkdown(v.name) && v.tab {
			v.source = !v.source
			v.loading = true
			return loadView(v, m.cfg.ViewerMaxBytes, v.tail, false, m.cfg.ViewerStyle)
		}
	}
	return nil
}

// ---- view --------------------------------------------------------------

func (m *Model) View() string {
	if m.width == 0 {
		return ""
	}
	if m.mode == modeHelp {
		return m.helpView()
	}
	dialog := m.dialogView()
	m.syncWrap()
	if m.viewer != nil {
		h := m.height
		if dialog != "" {
			h -= lipgloss.Height(dialog)
			return m.viewer.view(m.width, h, m.tabBar()) + "\n" + dialog
		}
		return m.viewer.view(m.width, h, m.tabBar())
	}
	if m.editor != nil {
		h := m.height
		if dialog != "" {
			h -= lipgloss.Height(dialog)
			return m.renderEditor(h) + "\n" + dialog
		}
		return m.renderEditor(h)
	}
	if m.syncv != nil {
		h := m.height
		if dialog != "" {
			h -= lipgloss.Height(dialog)
			return m.renderSync(h) + "\n" + dialog
		}
		return m.renderSync(h)
	}
	if m.linksOpen {
		h := m.height
		if dialog != "" {
			h -= lipgloss.Height(dialog)
			return m.renderLinks(h) + "\n" + dialog
		}
		return m.renderLinks(h)
	}
	ph := m.paneHeight()
	lw := m.width / 2
	for i, p := range m.panes {
		p.edit = ""
		p.quota, p.quotaFull = "", false
		if p.fs.IsRemote() {
			p.quota, p.quotaFull = m.quotaText(p.cwd)
		}
		if m.mode == modePath && m.path.pane == i {
			w := lw
			if i == 1 {
				w = m.width - lw
			}
			m.input.Width = max(w-2-ansi.StringWidth(p.fs.Label())-2-1, 4)
			p.edit = m.input.View()
		}
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		m.panes[0].render(lw, ph, m.active == 0, m.paneBadge(0)),
		m.panes[1].render(m.width-lw, ph, m.active == 1, m.paneBadge(1)))
	parts := []string{body}
	if dialog != "" {
		parts = append(parts, dialog)
	}
	links := m.linkSummary()
	for _, sum := range []string{m.xferSummary(), m.shellSummary(), m.tabSummary(), m.offlineSummary()} {
		if sum == "" {
			continue
		}
		if links != "" {
			links = sum + "   " + links
		} else {
			links = sum
		}
	}
	sw := ansi.StringWidth(links)
	status := ansi.Truncate(m.status, max(m.width-sw-2, 1), "…")
	if m.statusErr {
		status = errStyle.Render(status)
	} else {
		status = okStyle.Render(status)
	}
	if links != "" {
		status += strings.Repeat(" ", max(m.width-ansi.StringWidth(status)-sw, 1)) + links
	}
	// "? help" and "q quit" always stay visible, the rest is cut to fit.
	tail := hints(m.width, m.keys.helpKeys("?"), "help", m.keys.helpKeys("q"), "quit")
	keys := []string{"Tab", "side", "Space", "select", "c", "copy", "m", "move", "o", "open", "p", "app", "/", "jump", "Ctrl+f", "find",
		"n", "new dir", "f", "new file", "s", "sync", "Ctrl+l", "links", ":", "run", "Ctrl+t", "shell", "Ctrl+s", "last shell",
		"b", "bookmarks", "=", "mirror", "d", "delete", "r", "rename", "u", "sort", "Ctrl+p", "transfers", "g", "go to"}
	if m.localOnly {
		keys = slices.DeleteFunc(keys, func(s string) bool { return s == "s" || s == "sync" || s == "Ctrl+l" || s == "links" })
	}
	for i := 0; i < len(keys); i += 2 {
		keys[i] = m.keys.helpKeys(keys[i])
	}
	parts = append(parts, status, hints(m.width-ansi.StringWidth(tail), keys...)+tail)
	return strings.Join(parts, "\n")
}

func (m *Model) dialogView() string {
	var content string
	inner := m.width - 4
	switch m.mode {
	case modeInput:
		content = titleStyle.Render(m.inputTitle) + "\n" + m.input.View() + "\n" +
			hints(inner, "Enter", "OK", "Esc", "cancel")
	case modeConfirm:
		content = m.confirmText + "\n" + hints(inner, "y/Enter", "yes", "n/Esc", "no")
	case modeMenu:
		content = m.menuView(inner)
	case modeBookmarks:
		content = m.bookmarksView(inner)
	case modeQuickJump:
		content = m.quickJumpView(inner)
	case modeJump:
		content = m.jumpView(inner)
	case modePath:
		content = m.pathFieldView(inner)
	case modeTransfer:
		content = m.transferView(inner)
	case modeSearch:
		content = m.searchView(inner)
	case modeTrash:
		content = m.trashViewDraw(inner)
	case modeJobs:
		content = m.jobsViewDraw(inner)
	case modeShells:
		content = m.shellTabsView(inner)
	default:
		return ""
	}
	return dialogStyle.Width(m.width - 2).Render(content)
}

func (m *Model) helpView() string {
	rows := [][2]string{
		{"← → Tab", "go to the left / right side"},
		{"↑↓ PgUp PgDn Home End", "move (also j/k)"},
		{"Enter l", "open directory / view file"},
		{"Backspace h", "up one level"},
		{"Space", "mark entry (Ins: mark and go down)"},
		{"y", "copy the paths of the marked entries (one per line), else of the entry under the cursor; on .. the directory"},
		{"Shift+↑↓", "mark a range"},
		{"a  Ctrl+a", "mark all / none, mark all"},
		{"+", "select by pattern (*.nc)"},
		{"c", "copy selection to the other side (runs in the background)"},
		{"m", "move selection to the other side (runs in the background)"},
		{"Ctrl+p", "progress of the running copies and moves, x cancels one"},
		{"Ctrl+c Ctrl+x", "take the selection to copy / to move"},
		{"Ctrl+v", "paste it into the current directory, either side (same directory: \"name copy\")"},
		{"o", "open the file (highlighting, CSV table, JSON) as a tab that follows it; NetCDF shows ncdump -h; images/PDF/Office open in their app; on a directory: back to the last tab"},
		{"p", "open in the program of the system: text in Notepad, directories in Explorer (server files: saves are uploaded)"},
		{"/", "jump while typing: first name that starts with the text"},
		{"Ctrl+f", "find names below the current directory (* ? wildcards, any case), Tab: text in files; Enter goes there, o opens"},
		{"n", "create directory"},
		{"f", "create empty file"},
		{"r", "rename"},
		{"d Del", "delete (all marked entries): to the trash (server) or the recycle bin, p permanently"},
		{"Ctrl+z", "bring the last delete on the server back from the trash"},
		{"Ctrl+d", "the deleted entries on the server (trash): Enter brings them back, d deletes them permanently"},
		{"Ctrl+b", "your SLURM (batch) jobs of today, ← earlier days: Enter job directory, o follow the output, g log dir, x scancel, n sbatch"},
		{"Ctrl+u", "disk usage: sizes of the directories here and 3 levels below (du on the server), u then s sorts by them; again: stop"},
		{"g", "edit the path: the list follows, Tab takes a name, Ctrl+c copy, Ctrl+o Explorer"},
		{"~", "home directory"},
		{",", "settings: edit the config file here, Ctrl+s applies it at once"},
		{"u", "sort by name, size, date or extension, for this directory or all (saved); the same choice again reverses it"},
		{".", "toggle hidden files"},
		{"Ctrl+r", "reload; while the connection is gone: try to connect now"},
		{"b", "bookmark list, its last line saves both current directories as a project pair"},
		{"1–9  ' + key", "jump to bookmark on the active side, = then moves the other side"},
		{"=", "open the matching subdirectory on the other side (project pairs and links; from outside a link: into it)"},
		{":", "run a command in the current directory (↑↓ history)"},
		{"Ctrl+t", "open a new shell in the current directory, it keeps running in the background"},
		{"Ctrl+s", "back to the last shell"},
		{"t", "the shells as tabs: switch, open a new one, close"},
		{"s", "compare both directories and sync (nothing is written before you confirm)"},
		{"Ctrl+l", "sync links: keep two directories in sync automatically"},
		{"q", "quit (asks first while transfers run)"},
		{"Esc", "in the panes: unmark all, then quit after a question"},
		{"", ""},
		{"Esc", "closes every view and dialog"},
		{"Output:", "Ctrl+c stops the command, Esc closes (and stops it)"},
		{"Shell:", "Ctrl+s back to ferry, Ctrl+→ Ctrl+← (Ctrl+PgDn Ctrl+PgUp) next / previous shell, Ctrl+t new shell, Ctrl+k keep it after ferry closes ([shell_keys])"},
		{"", "server shells: Shift+↑ goes into the output, Shift+↑↓ mark lines, ↑↓ move, y or Enter copy, Esc back; the wheel scrolls, dragging copies"},
		{"Viewer:", "↑↓ PgUp PgDn Home End (g G, in a large file they load its start / end), Shift+←→ or h l sideways, w or Alt+z wrap long lines, / or Ctrl+f search, Ctrl+↓ Enter n next, Ctrl+↑ N previous"},
		{"", "← → Tab Shift+Tab 1–9 other open file, Esc back to the panes (the file stays open), x close"},
		{"", "F follow on/off: what a program writes to the file appears at once, at the end the view moves along"},
		{"", "Shift+↑↓ or drag marks lines, y copies (without marks: all), e edits this file (text up to 1 MB)"},
		{"", "While editing no other file can be opened: save or discard first (Esc), then you are back in the tab"},
		{"Editor:", "Ctrl+s save, Shift+arrows or drag mark, Ctrl+c/X/V, Ctrl+z/Y undo/redo, Ctrl+f find, Ctrl+↓ Ctrl+g next, Ctrl+↑ previous, Ctrl+b replace step by step, Alt+z wrap long lines, Esc close"},
		{"Mouse:", "click, double click opens, Ctrl+click marks one, Shift+click marks a range, right click menu"},
		{"", "to select text in the terminal hold Shift while dragging"},
	}
	if m.localOnly {
		rows = slices.DeleteFunc(rows, func(r [2]string) bool { return r[0] == "s" || r[0] == "Ctrl+l" })
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("ferry – keys") + "\n\n")
	panes := true // the rows up to the first empty one are the file panes
	for _, r := range rows {
		if r[0] == "" && r[1] == "" {
			panes = false
		}
		if panes {
			r[0] = m.keys.helpKeys(r[0])
		}
		b.WriteString(keyStyle.Render(padRight(r[0], 24)) + r[1] + "\n")
	}
	b.WriteString("\n" + dimStyle.Render("Config: "+m.cfg.FilePath()+" (, edits it)\npress any key to close"))
	return b.String()
}
