package sshx

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func knownHostsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(home, ".ssh", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return "", err
	}
	f.Close()
	return p, nil
}

// hostKeyCallback checks known_hosts and asks before trusting a new host. It
// also returns the host key algorithms already known for this host. Without
// them the server may present a key type we have no entry for, and
// knownhosts reports that as a mismatch.
func hostKeyCallback(t Target, pr Prompter) (ssh.HostKeyCallback, []string, error) {
	p, err := knownHostsPath()
	if err != nil {
		return nil, nil, err
	}
	kh, err := knownhosts.New(p)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", p, err)
	}

	cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := kh(hostname, remote, key)
		var ke *knownhosts.KeyError
		if !errors.As(err, &ke) {
			return err
		}
		if len(ke.Want) > 0 {
			return fmt.Errorf("WARNING: host key of %s has changed (%s %s). "+
				"Possible attack or reinstalled server. Check the entry in %s",
				hostname, key.Type(), ssh.FingerprintSHA256(key), p)
		}
		ans, perr := pr.Line(fmt.Sprintf("Unknown host %s\n  %s %s\nTrust it and add it to known_hosts? (yes/no): ",
			hostname, key.Type(), ssh.FingerprintSHA256(key)))
		if perr != nil {
			return perr
		}
		switch strings.ToLower(strings.TrimSpace(ans)) {
		case "ja", "j", "yes", "y":
		default:
			return errors.New("host key rejected")
		}
		f, ferr := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if ferr != nil {
			return ferr
		}
		defer f.Close()
		_, ferr = fmt.Fprintln(f, knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key))
		return ferr
	}

	return cb, knownAlgorithms(kh, t), nil
}

type probeKey struct{}

func (probeKey) Type() string                        { return "ferry-probe" }
func (probeKey) Marshal() []byte                     { return []byte("ferry-probe") }
func (probeKey) Verify([]byte, *ssh.Signature) error { return errors.New("probe") }

func knownAlgorithms(kh ssh.HostKeyCallback, t Target) []string {
	addr := &net.TCPAddr{IP: net.IPv4zero}
	var ke *knownhosts.KeyError
	if err := kh(t.Addr(), addr, probeKey{}); !errors.As(err, &ke) || len(ke.Want) == 0 {
		return nil
	}
	var algos []string
	for _, w := range ke.Want {
		switch typ := w.Key.Type(); typ {
		case ssh.KeyAlgoRSA:
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			algos = append(algos, typ)
		}
	}
	return algos
}
