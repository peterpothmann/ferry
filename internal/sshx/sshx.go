// Package sshx opens SSH connections the way OpenSSH would: it reads
// ~/.ssh/config (HostName, User, Port, IdentityFile, ProxyJump), uses the SSH
// agent, falls back to key files, keyboard-interactive (2FA) and password, and
// checks ~/.ssh/known_hosts.
package sshx

import (
	"fmt"
	"net"
	"os"
	"os/user"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Prompter asks the user for input. Password must not echo. Note shows a
// message without asking.
type Prompter interface {
	Password(prompt string) (string, error)
	Line(prompt string) (string, error)
	Note(text string)
}

// Target is a resolved SSH destination.
type Target struct {
	Alias string // name as typed / Host entry in ~/.ssh/config
	User  string
	Host  string
	Port  string
}

func (t Target) Addr() string { return net.JoinHostPort(t.Host, t.Port) }

// Resolve turns "[user@]alias[:port]" into a Target using ~/.ssh/config.
func Resolve(arg string) Target {
	t := Target{}
	hostport := arg
	if i := strings.LastIndex(arg, "@"); i >= 0 {
		t.User, hostport = arg[:i], arg[i+1:]
	}
	t.Alias = hostport
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		t.Alias, t.Port = h, p
	}
	t.Host = sshConfig.Get(t.Alias, "HostName")
	if t.Host == "" {
		t.Host = t.Alias
	}
	if t.Port == "" {
		t.Port = sshConfig.Get(t.Alias, "Port")
	}
	if t.Port == "" {
		t.Port = "22"
	}
	if t.User == "" {
		t.User = sshConfig.Get(t.Alias, "User")
	}
	if t.User == "" {
		t.User = localUser()
	}
	return t
}

func localUser() string {
	if u, err := user.Current(); err == nil {
		name := u.Username
		if i := strings.LastIndex(name, `\`); i >= 0 { // DOMAIN\user on Windows
			name = name[i+1:]
		}
		return name
	}
	return os.Getenv("USER")
}

// Dial connects to t, through the ProxyJump hosts configured for it.
func Dial(t Target, pr Prompter) (*ssh.Client, error) {
	return dial(t, pr, 0)
}

func dial(t Target, pr Prompter, depth int) (*ssh.Client, error) {
	if depth > 5 {
		return nil, fmt.Errorf("ProxyJump: too many hops")
	}
	if pc := sshConfig.Get(t.Alias, "ProxyCommand"); pc != "" && pc != "none" {
		return nil, fmt.Errorf("%s: ProxyCommand is not supported, use ProxyJump", t.Alias)
	}
	jump := sshConfig.Get(t.Alias, "ProxyJump")
	if jump == "" || jump == "none" {
		cfg, err := clientConfig(t, pr)
		if err != nil {
			return nil, err
		}
		return ssh.Dial("tcp", t.Addr(), cfg)
	}
	var via *ssh.Client
	for _, h := range strings.Split(jump, ",") {
		ht := Resolve(strings.TrimSpace(h))
		pr.Note(fmt.Sprintf("  via %s@%s", ht.User, ht.Addr()))
		var err error
		if via == nil {
			via, err = dial(ht, pr, depth+1)
		} else {
			via, err = dialVia(via, ht, pr)
		}
		if err != nil {
			return nil, fmt.Errorf("jump host %s: %w", ht.Alias, err)
		}
	}
	return dialVia(via, t, pr)
}

func dialVia(via *ssh.Client, t Target, pr Prompter) (*ssh.Client, error) {
	cfg, err := clientConfig(t, pr)
	if err != nil {
		return nil, err
	}
	conn, err := via.Dial("tcp", t.Addr())
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, t.Addr(), cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func clientConfig(t Target, pr Prompter) (*ssh.ClientConfig, error) {
	hk, algos, err := hostKeyCallback(t, pr)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:              t.User,
		Auth:              authMethods(t, pr),
		HostKeyCallback:   hk,
		HostKeyAlgorithms: algos,
		Timeout:           20 * time.Second,
	}
	if err := applyAlgorithms(cfg, t.Alias); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Ping sends an OpenSSH keepalive and waits up to timeout for the answer. A
// connection whose network is gone (VPN down, sleep) does not fail on its
// own, TCP keeps waiting, so a missing answer closes c.
func Ping(c *ssh.Client, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case err := <-done:
		if err != nil {
			c.Close()
		}
		return err
	case <-t.C:
		c.Close()
		return fmt.Errorf("no answer from the server for %s", timeout)
	}
}
