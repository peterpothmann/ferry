// Package link keeps the connection to the server. When it breaks (VPN or
// WLAN gone, the laptop slept), Conn dials again in the background and
// replaces the SSH and SFTP clients, so everything that asks Conn for them
// works again afterwards. A login that needs input (password, 2FA, an
// unknown host key) waits for Login, which the UI runs on the terminal.
package link

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"ferry/internal/sshx"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// ErrDown is returned while the connection is gone.
var ErrDown = errors.New("not connected to the server, reconnecting")

// A break is noticed within pingEvery + pingTimeout. Tests shorten them.
var (
	pingEvery   = 15 * time.Second
	pingTimeout = 20 * time.Second
	firstWait   = time.Second
	maxWait     = 30 * time.Second
)

// State of the connection.
type State int

const (
	Up        State = iota
	Down            // gone, dialing again in the background
	NeedLogin       // the server is reachable, the login needs input: call Login
)

// Event reports a change of the state.
type Event struct {
	State State
	Tries int   // Down: failed attempts so far
	Err   error // Down: why the last attempt failed
}

// Dialer opens a new SSH connection. It must ask pr for every input and
// print through pr.Note only.
type Dialer func(pr sshx.Prompter) (*ssh.Client, error)

type Conn struct {
	dial Dialer

	mu     sync.Mutex
	ssh    *ssh.Client
	sftp   *sftp.Client
	state  State
	closed bool

	events chan Event
	down   chan struct{} // the connection ended, run dials again
	kick   chan struct{} // Retry and Login: stop waiting
	stop   chan struct{}
}

// New takes the connection made at the start and watches it.
func New(sc *ssh.Client, dial Dialer) (*Conn, error) {
	fc, err := newSFTP(sc)
	if err != nil {
		return nil, err
	}
	c := &Conn{dial: dial, ssh: sc, sftp: fc, events: make(chan Event, 16), down: make(chan struct{}, 1),
		kick: make(chan struct{}, 1), stop: make(chan struct{})}
	go c.watch(sc, fc)
	go c.run()
	return c, nil
}

func (c *Conn) current() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// run is the one goroutine that dials again, so two attempts never race.
func (c *Conn) run() {
	for {
		select {
		case <-c.stop:
			return
		case <-c.down:
		}
		if c.current() == Up { // a signal from before the last login
			continue
		}
		if !c.redial() {
			return
		}
	}
}

func newSFTP(sc *ssh.Client) (*sftp.Client, error) {
	fc, err := sftp.NewClient(sc, sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(64))
	if err != nil {
		return nil, fmt.Errorf("starting SFTP: %w", err)
	}
	return fc, nil
}

// Events reports the changes of the state. It is never closed.
func (c *Conn) Events() <-chan Event { return c.events }

func (c *Conn) emit(e Event) {
	select {
	case c.events <- e:
	default: // nobody listens, the next event says the same
	}
}

// SFTP returns the current SFTP client, or ErrDown.
func (c *Conn) SFTP() (*sftp.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != Up {
		return nil, ErrDown
	}
	return c.sftp, nil
}

// SSH returns the current SSH client, or ErrDown.
func (c *Conn) SSH() (*ssh.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != Up {
		return nil, ErrDown
	}
	return c.ssh, nil
}

// Check asks the server for an answer right away. A connection that does not
// answer is closed, which starts the reconnect.
func (c *Conn) Check() bool {
	sc, err := c.SSH()
	if err != nil {
		return false
	}
	return sshx.Ping(sc, pingTimeout) == nil
}

// watch pings the server and notices when the connection ends.
func (c *Conn) watch(sc *ssh.Client, fc *sftp.Client) {
	ended := make(chan struct{})
	go func() {
		sc.Wait()
		close(ended)
	}()
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ended:
			c.lost(sc, fc)
			return
		case <-t.C:
			go sshx.Ping(sc, pingTimeout) // a missing answer closes sc, ended follows
		}
	}
}

func (c *Conn) lost(sc *ssh.Client, fc *sftp.Client) {
	sc.Close()
	fc.Close()
	c.mu.Lock()
	if c.closed || c.ssh != sc {
		c.mu.Unlock()
		return
	}
	c.state = Down
	c.mu.Unlock()
	c.emit(Event{State: Down})
	select {
	case c.down <- struct{}{}:
	default:
	}
}

// quiet is the prompter of the attempts in the background: it never asks,
// it notes that the login needs input.
type quiet struct{ asked atomic.Bool }

var errNeedsInput = errors.New("the login needs input")

func (q *quiet) Password(string) (string, error) { q.asked.Store(true); return "", errNeedsInput }
func (q *quiet) Line(string) (string, error)     { q.asked.Store(true); return "", errNeedsInput }
func (q *quiet) Note(string)                     {}

// redial tries again and again, with growing pauses, until the connection is
// back (true) or Close (false). When the login needs input it waits for Login
// or Retry.
func (c *Conn) redial() bool {
	wait := firstWait
	for tries := 1; ; tries++ {
		if !c.pause(wait) {
			return false
		}
		if c.current() == Up { // Login got through
			return true
		}
		q := &quiet{}
		sc, err := c.dial(q)
		if err == nil {
			if err = c.set(sc); err == nil {
				return true
			}
			sc.Close()
		}
		if !q.asked.Load() {
			c.emit(Event{State: Down, Tries: tries, Err: err})
			wait = min(max(wait*2, firstWait), maxWait)
			continue
		}
		c.mu.Lock()
		c.state = NeedLogin
		c.mu.Unlock()
		c.emit(Event{State: NeedLogin})
		if !c.pause(-1) {
			return false
		}
		c.mu.Lock()
		up := c.state == Up
		if !up {
			c.state = Down
		}
		c.mu.Unlock()
		if up {
			return true
		}
		wait, tries = 0, 0 // Retry: at once
	}
}

// pause waits d (forever if d < 0) or until Retry. It reports false after
// Close.
func (c *Conn) pause(d time.Duration) bool {
	var t <-chan time.Time
	if d >= 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		t = timer.C
	}
	select {
	case <-c.stop:
		return false
	case <-c.kick:
	case <-t:
	}
	return true
}

// set makes sc the connection.
func (c *Conn) set(sc *ssh.Client) error {
	fc, err := newSFTP(sc)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		fc.Close()
		return net.ErrClosed
	}
	c.ssh, c.sftp, c.state = sc, fc, Up
	c.mu.Unlock()
	go c.watch(sc, fc)
	c.emit(Event{State: Up})
	return nil
}

// Retry makes the next attempt now, also after NeedLogin.
func (c *Conn) Retry() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// Login dials with pr, which may ask the user. It runs while the terminal
// belongs to the prompts. On success the connection is back.
func (c *Conn) Login(pr sshx.Prompter) error {
	c.mu.Lock()
	if c.state == Up {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	sc, err := c.dial(pr)
	if err != nil {
		return err
	}
	if err := c.set(sc); err != nil {
		sc.Close()
		return err
	}
	c.Retry() // ends the wait of redial
	return nil
}

// Waiting reports that the login needs input, see Login.
func (c *Conn) Waiting() bool { return c.current() == NeedLogin }

// Close ends the connection and the attempts.
func (c *Conn) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	sc, fc := c.ssh, c.sftp
	c.mu.Unlock()
	close(c.stop)
	sc.Close() // first: closing SFTP alone waits for an answer that a dead network never brings
	fc.Close()
}

// IsLost reports an error that comes from a broken connection.
func IsLost(err error) bool {
	return errors.Is(err, ErrDown) || errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, net.ErrClosed)
}
