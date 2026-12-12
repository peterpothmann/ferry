// Command ferry is a two-pane file manager for local <-> SSH/SFTP transfers.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"time"

	"ferry/internal/autosync"
	"ferry/internal/config"
	"ferry/internal/demo"
	"ferry/internal/fsys"
	"ferry/internal/link"
	"ferry/internal/setup"
	"ferry/internal/shell"
	"ferry/internal/sshx"
	"ferry/internal/ui"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/crypto/ssh"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ferry:", err)
		os.Exit(1)
	}
}

func run() error {
	localDir := flag.String("l", "", "left start directory (default: current directory)")
	remoteDir := flag.String("r", "", "right start directory (default: server home, or the current directory without host)")
	demoMode := flag.Bool("demo", false, "run without a server, using an in-memory SFTP server with sample files")
	showVersion := flag.Bool("version", false, "print version")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: ferry [options] [[user@]host[:port]]\n"+
			"       ferry [options] watch [user@]host[:port]\n"+
			"       ferry setup [name]\n\n"+
			"host is an entry from ~/.ssh/config or a host name.\n"+
			"Without host, both sides show local directories.\n"+
			"watch runs the sync links of host without the file manager, until Ctrl+c.\n"+
			"setup walks through a new server: ~/.ssh/config, SSH key, key on the server, a check.\n\nOptions:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("ferry", version)
		return nil
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	args := flag.Args()
	if len(args) > 0 && args[0] == "setup" {
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		return setup.Run(name)
	}
	watch := len(args) > 0 && args[0] == "watch"
	if watch {
		args = args[1:]
	}
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	if arg == "" && !*demoMode {
		if watch {
			flag.Usage()
			os.Exit(2)
		}
		return runUI(ui.Options{
			Config:    cfg,
			Host:      config.LocalHost,
			Local:     fsys.NewLocal(),
			Remote:    fsys.NewLocal(),
			LocalDir:  *localDir,
			RemoteDir: *remoteDir,
			Runners:   [2]shell.Runner{shell.NewLocal(cfg.LocalShell), shell.NewLocal(cfg.LocalShell)},
			LocalOnly: true,
		})
	}
	c, err := connect(cfg, arg, *demoMode)
	if err != nil {
		if t := sshx.Resolve(arg); !*demoMode && !sshx.Configured(t.Alias) {
			return fmt.Errorf("%w\n\n%s is not in ~/.ssh/config. ferry setup %s walks through setting it up", err, t.Alias, t.Alias)
		}
		return err
	}
	defer c.close()

	if watch {
		return watchLinks(cfg, c)
	}
	return runUI(ui.Options{
		Config:    cfg,
		Host:      c.host,
		Local:     fsys.NewLocal(),
		Remote:    c.remote,
		LocalDir:  *localDir,
		RemoteDir: *remoteDir,
		Runners:   c.runners,
		AutoSync:  true,
		Link:      uiLink(c.link),
	})
}

// uiLink keeps a nil *link.Conn from becoming a non-nil interface.
func uiLink(c *link.Conn) ui.Link {
	if c == nil {
		return nil
	}
	return c
}

func runUI(o ui.Options) error {
	m := ui.New(o)
	defer m.Close()
	// Mouse reporting also stops Windows Terminal from pasting on right click.
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

type conn struct {
	host    string // alias, scopes bookmarks and links
	remote  *fsys.Remote
	runners [2]shell.Runner
	link    *link.Conn // nil in the demo
	close   func()
}

func connect(cfg *config.Config, arg string, demoMode bool) (*conn, error) {
	c := &conn{runners: [2]shell.Runner{shell.NewLocal(cfg.LocalShell), nil}}
	if demoMode {
		cl, err := demo.Client(true)
		if err != nil {
			return nil, err
		}
		c.host = "demo"
		c.remote = fsys.NewRemote(cl, "demo@memory")
		c.close = func() { c.remote.Close() }
		return c, nil
	}
	t := sshx.Resolve(arg)
	fmt.Fprintf(os.Stderr, "Connecting to %s@%s …\n", t.User, t.Addr())
	dial := func(pr sshx.Prompter) (*ssh.Client, error) { return sshx.Dial(t, pr) }
	sc, err := dial(sshx.NewTermPrompter())
	if err != nil {
		return nil, err
	}
	lc, err := link.New(sc, dial)
	if err != nil {
		sc.Close()
		return nil, err
	}
	c.host, c.link = t.Alias, lc
	c.remote = fsys.NewRemoteFunc(lc.SFTP, t.User+"@"+t.Alias)
	c.runners[1] = &shell.Remote{Client: lc.SSH, Wrap: cfg.RemoteShell, NoTmux: !cfg.ServerShellTmux}
	c.close = lc.Close
	return c, nil
}

// watchLinks runs the links of the host and prints what they do. It reloads
// the config file when it changes, so links created in another ferry start
// here too.
func watchLinks(cfg *config.Config, c *conn) error {
	var mu sync.Mutex
	logf := func(format string, a ...any) {
		mu.Lock()
		fmt.Printf(time.Now().Format("15:04:05")+" "+format+"\n", a...)
		mu.Unlock()
	}
	e := autosync.New(autosync.Options{
		Host: c.host, Local: fsys.NewLocal(), Remote: c.remote, RemoteRunner: c.runners[1],
		StateDir: cfg.SyncStateDir(), BackupRoot: cfg.BackupRoot(), Keep: cfg.SyncBackups,
		Ignore:         cfg.SyncIgnore,
		LocalInterval:  time.Duration(cfg.WatchLocalSeconds) * time.Second,
		RemoteInterval: time.Duration(cfg.WatchRemoteSeconds) * time.Second,
		OnEvent: func(ev autosync.Event) {
			mark := ""
			if ev.Err {
				mark = "ERROR "
			}
			logf("%-14s %s%s", ev.Link, mark, ev.Text)
		},
	})
	defer e.Close()

	links := cfg.LinksFor(c.host)
	if len(links) == 0 {
		logf("no links for %s yet, waiting for the config (%s) to get one. Create links in ferry with L.", c.host, cfg.FilePath())
	}
	e.Set(links)
	for _, s := range e.States() {
		if s.Phase == autosync.Failed {
			logf("%-14s ERROR %s", s.Link.Name, s.Err)
		}
	}
	logf("watching %d link(s), Ctrl+c stops", len(links))

	var events <-chan link.Event
	if c.link != nil {
		events = c.link.Events()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	modTime := func() time.Time {
		fi, err := os.Stat(cfg.FilePath())
		if err != nil {
			return time.Time{}
		}
		return fi.ModTime()
	}
	seen := modTime()
	for {
		select {
		case <-stop:
			logf("stopping, running copies are cancelled")
			return nil
		case ev := <-events:
			switch ev.State {
			case link.Down:
				if ev.Tries == 0 {
					logf("connection to %s lost, reconnecting", c.host)
				}
			case link.NeedLogin:
				logf("the server is back, the login needs input")
				mu.Lock()
				err := c.link.Login(sshx.NewTermPrompter())
				mu.Unlock()
				if err != nil {
					logf("login failed: %v, trying again", err)
					c.link.Retry()
				}
			case link.Up:
				logf("connected to %s again", c.host)
				for _, l := range cfg.LinksFor(c.host) {
					e.SyncNow(l.Name)
				}
			}
		case <-tick.C:
			if mt := modTime(); !mt.Equal(seen) {
				seen = mt
				nc, err := config.LoadFile(cfg.FilePath())
				if err != nil {
					logf("config: %v", err)
					continue
				}
				e.Set(nc.LinksFor(c.host))
				logf("config changed, %d link(s)", len(nc.LinksFor(c.host)))
			}
		}
	}
}
