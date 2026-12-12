package sshx

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// authMethods tries, in this order: public keys (agent first, then key
// files), keyboard-interactive (covers OTP / 2FA prompts), password.
func authMethods(t Target, pr Prompter) []ssh.AuthMethod {
	keys := ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
		var out []ssh.Signer
		seen := map[string]bool{}
		addSigner := func(s ssh.Signer) {
			k := string(s.PublicKey().Marshal())
			if !seen[k] {
				seen[k] = true
				out = append(out, s)
			}
		}
		if conn, err := dialAgent(); err == nil {
			if signers, err := agent.NewClient(conn).Signers(); err == nil {
				for _, s := range signers {
					addSigner(s)
				}
			}
		}
		for _, f := range identityFiles(t.Alias) {
			if s := loadKey(f, pr); s != nil {
				addSigner(s)
			}
		}
		return out, nil
	})

	kbd := ssh.KeyboardInteractive(func(name, instruction string, questions []string, echos []bool) ([]string, error) {
		if name != "" {
			pr.Note(name)
		}
		if instruction != "" {
			pr.Note(instruction)
		}
		answers := make([]string, len(questions))
		for i, q := range questions {
			var err error
			if echos[i] {
				answers[i], err = pr.Line(q)
			} else {
				answers[i], err = pr.Password(q)
			}
			if err != nil {
				return nil, err
			}
		}
		return answers, nil
	})

	pw := ssh.PasswordCallback(func() (string, error) {
		return pr.Password(fmt.Sprintf("Password for %s@%s: ", t.User, t.Host))
	})

	return []ssh.AuthMethod{keys, kbd, pw}
}

func identityFiles(alias string) []string {
	home, _ := os.UserHomeDir()
	var files []string
	seen := map[string]bool{}
	add := func(p string) {
		if strings.HasPrefix(p, "~") {
			p = filepath.Join(home, p[1:])
		}
		p = filepath.Clean(p)
		if seen[p] {
			return
		}
		seen[p] = true
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	}
	for _, f := range sshConfig.GetAll(alias, "IdentityFile") {
		add(f)
	}
	for _, f := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
		add(filepath.Join(home, ".ssh", f))
	}
	return files
}

// loadKey returns a signer for an unencrypted key, or a lazySigner for an
// encrypted key that asks for the passphrase only when the server accepts it.
func loadKey(path string, pr Prompter) ssh.Signer {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	s, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return s
	}
	var pme *ssh.PassphraseMissingError
	if !errors.As(err, &pme) {
		return nil
	}
	pub := pme.PublicKey
	if pub == nil {
		if b, err := os.ReadFile(path + ".pub"); err == nil {
			pub, _, _, _, _ = ssh.ParseAuthorizedKey(bytes.TrimSpace(b))
		}
	}
	if pub == nil {
		return nil
	}
	return &lazySigner{path: path, data: data, pub: pub, pr: pr}
}

type lazySigner struct {
	path string
	data []byte
	pub  ssh.PublicKey
	pr   Prompter

	mu    sync.Mutex
	inner ssh.Signer
	err   error
}

func (s *lazySigner) PublicKey() ssh.PublicKey { return s.pub }

func (s *lazySigner) load() (ssh.Signer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inner != nil || s.err != nil {
		return s.inner, s.err
	}
	for i := 0; i < 3; i++ {
		pass, err := s.pr.Password(fmt.Sprintf("Passphrase for %s: ", s.path))
		if err != nil {
			s.err = err
			return nil, err
		}
		if signer, err := ssh.ParsePrivateKeyWithPassphrase(s.data, []byte(pass)); err == nil {
			s.inner = signer
			return signer, nil
		}
		s.pr.Note("Wrong passphrase.")
	}
	s.err = errors.New("wrong passphrase three times")
	return nil, s.err
}

func (s *lazySigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	in, err := s.load()
	if err != nil {
		return nil, err
	}
	return in.Sign(rand, data)
}

// SignWithAlgorithm is required so RSA keys use rsa-sha2-256/512, which
// current OpenSSH servers demand instead of SHA-1.
func (s *lazySigner) SignWithAlgorithm(rand io.Reader, data []byte, algo string) (*ssh.Signature, error) {
	in, err := s.load()
	if err != nil {
		return nil, err
	}
	if as, ok := in.(ssh.AlgorithmSigner); ok {
		return as.SignWithAlgorithm(rand, data, algo)
	}
	return in.Sign(rand, data)
}
