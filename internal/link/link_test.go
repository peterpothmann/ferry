package link

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ferry/internal/sshx"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// server is an SSH server with an SFTP subsystem whose files survive
// reconnects. Its switches simulate a broken network.
type server struct {
	ln       net.Listener
	key      ssh.Signer
	files    sftp.Handlers
	mu       sync.Mutex
	conns    []net.Conn
	password atomic.Bool // the login needs the password "secret"
	deaf     atomic.Bool // open connections stop answering, as when the VPN is gone
	refuse   atomic.Bool // new connections fail, the network is unreachable
}

func newServer(t *testing.T) *server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewSignerFromKey(priv)
	s := &server{ln: ln, key: key, files: sftp.InMemHandler()}
	t.Cleanup(func() { ln.Close(); s.drop() })
	go s.serve()
	return s
}

func (s *server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		go s.handle(c)
	}
}

func (s *server) handle(c net.Conn) {
	cfg := &ssh.ServerConfig{NoClientAuth: !s.password.Load(),
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if string(pw) == "secret" {
				return nil, nil
			}
			return nil, errors.New("wrong password")
		}}
	cfg.AddHostKey(s.key)
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		c.Close()
		return
	}
	go func() {
		for r := range reqs {
			for s.deaf.Load() {
				time.Sleep(10 * time.Millisecond)
			}
			r.Reply(true, nil)
		}
	}()
	for nc := range chans {
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				ok := r.Type == "subsystem" && len(r.Payload) > 4 && string(r.Payload[4:]) == "sftp"
				r.Reply(ok, nil)
				if ok {
					go sftp.NewRequestServer(ch, s.files).Serve()
				}
			}
		}()
	}
}

// drop closes the open connections, as a network that is gone for good.
func (s *server) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.Close()
	}
	s.conns = nil
}

func (s *server) dial(pr sshx.Prompter) (*ssh.Client, error) {
	if s.refuse.Load() {
		return nil, errors.New("network is unreachable")
	}
	pw := ssh.PasswordCallback(func() (string, error) { return pr.Password("Password: ") })
	return ssh.Dial("tcp", s.ln.Addr().String(), &ssh.ClientConfig{User: "me", Auth: []ssh.AuthMethod{pw},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 2 * time.Second})
}

func TestMain(m *testing.M) {
	pingEvery, pingTimeout, firstWait, maxWait = 50*time.Millisecond, 200*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	os.Exit(m.Run())
}

func connect(t *testing.T, s *server) *Conn {
	t.Helper()
	sc, err := s.dial(nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(sc, s.dial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// next waits for an event of state want and returns it, events of other
// states before it are skipped.
func next(t *testing.T, c *Conn, want State) Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-c.Events():
			if e.State == want {
				return e
			}
		case <-deadline:
			t.Fatalf("no event %d", want)
		}
	}
}

func writeFile(t *testing.T, c *Conn, name, text string) {
	t.Helper()
	fc, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	f, err := fc.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte(text))
	f.Close()
}

func readFile(t *testing.T, c *Conn, name string) string {
	t.Helper()
	fc, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	f, err := fc.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	return string(b)
}

func TestReconnectAfterTheConnectionEnds(t *testing.T) {

	s := newServer(t)
	c := connect(t, s)
	writeFile(t, c, "/a.txt", "hello")

	s.refuse.Store(true) // the network stays away for a while
	s.drop()
	next(t, c, Down)
	if _, err := c.SFTP(); !errors.Is(err, ErrDown) {
		t.Errorf("SFTP while down: %v", err)
	}
	if e := next(t, c, Down); e.Tries == 0 || e.Err == nil {
		t.Errorf("a failed attempt reports nothing: %+v", e)
	}
	s.refuse.Store(false)
	next(t, c, Up)
	if got := readFile(t, c, "/a.txt"); got != "hello" {
		t.Errorf("after the reconnect: %q", got)
	}
	if !c.Check() {
		t.Error("Check after the reconnect")
	}
}

// A connection whose network is gone does not end by itself, the ping notices it.
func TestPingNoticesADeadNetwork(t *testing.T) {

	s := newServer(t)
	c := connect(t, s)
	s.deaf.Store(true)
	next(t, c, Down)
	s.deaf.Store(false)
	next(t, c, Up)
}

func TestLoginThatNeedsInput(t *testing.T) {

	s := newServer(t)
	c := connect(t, s)
	s.password.Store(true)
	s.drop()
	next(t, c, NeedLogin)
	if !c.Waiting() {
		t.Fatal("not waiting for the login")
	}
	if err := c.Login(answer("wrong")); err == nil {
		t.Fatal("a wrong password logged in")
	}
	if !c.Waiting() {
		t.Fatal("a failed login gave up waiting")
	}
	c.Retry() // Ctrl+r: the background attempt asks for the login again
	next(t, c, NeedLogin)
	if err := c.Login(answer("secret")); err != nil {
		t.Fatal(err)
	}
	next(t, c, Up)
	writeFile(t, c, "/b.txt", "back")
	if got := readFile(t, c, "/b.txt"); got != "back" {
		t.Errorf("after the login: %q", got)
	}
}

type answer string

func (a answer) Password(string) (string, error) { return string(a), nil }
func (a answer) Line(string) (string, error)     { return string(a), nil }
func (a answer) Note(string)                     {}

func TestIsLost(t *testing.T) {
	for _, err := range []error{ErrDown, sftp.ErrSSHFxConnectionLost, net.ErrClosed} {
		if !IsLost(errors.Join(errors.New("copy"), err)) {
			t.Errorf("%v is not lost", err)
		}
	}
	if IsLost(errors.New("permission denied")) {
		t.Error("permission denied is lost")
	}
}
