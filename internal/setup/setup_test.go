package setup

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/demo"
	"ferry/internal/sshx"

	"golang.org/x/crypto/ssh"
)

// answers replies to the questions in order and remembers them.
type answers struct {
	replies []string
	asked   []string
}

func (a *answers) Line(q string) (string, error) {
	a.asked = append(a.asked, q)
	if len(a.replies) == 0 {
		return "", errors.New("no more answers, asked: " + q)
	}
	r := a.replies[0]
	a.replies = a.replies[1:]
	return r, nil
}
func (a *answers) Password(q string) (string, error) { return a.Line(q) }
func (a *answers) Note(string)                       {}

func newPub(t *testing.T) ssh.PublicKey {
	t.Helper()
	pk, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(pk)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func testEnv(t *testing.T, replies ...string) (*Env, *answers, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	sshx.UseConfigFile(cfg)
	t.Cleanup(sshx.ReloadConfig)
	a := &answers{replies: replies}
	var out bytes.Buffer
	e := &Env{
		Pr: a, Out: &out, SSHDir: dir,
		KeyFiles:  func(string) []string { return nil },
		AgentKeys: func() ([]ssh.PublicKey, error) { return nil, errors.New("no agent") },
		Keygen:    func(string) error { return errors.New("no keygen in tests") },
		AgentAdd:  func(string) error { return nil },
		Dial:      func(sshx.Target) (*ssh.Client, error) { return nil, errors.New("dial tcp: no such host") },
		Reload:    func() { sshx.UseConfigFile(cfg) },
	}
	return e, a, &out
}

// A new name gets a Host block in ~/.ssh/config that ssh and ferry read, a
// failed connection stops with a hint.
func TestSetupAddsHostEntry(t *testing.T) {
	e, a, out := testEnv(t, "login.example.org", "pp", "2222", "gw.example.org", "n")
	cfg := filepath.Join(e.SSHDir, "config")
	os.WriteFile(cfg, []byte("Host other\r\n    HostName other.example.org"), 0o600)
	err := e.Run("cluster")
	if err == nil || !strings.Contains(out.String(), "Check the host name") {
		t.Fatalf("err %v, out:\n%s", err, out)
	}
	got, _ := os.ReadFile(cfg)
	want := "Host other\r\n    HostName other.example.org\r\n\r\nHost cluster\r\n    HostName login.example.org\r\n    User pp\r\n    Port 2222\r\n    ProxyJump gw.example.org\r\n"
	if string(got) != want {
		t.Errorf("config:\n%q\nwant\n%q", got, want)
	}
	tg := sshx.Resolve("cluster")
	if tg.Host != "login.example.org" || tg.User != "pp" || tg.Port != "2222" || sshx.ProxyJump("cluster") != "gw.example.org" {
		t.Errorf("resolved %+v, jump %q", tg, sshx.ProxyJump("cluster"))
	}
	if len(a.asked) != 5 { // address, user, port, gateway, create a key
		t.Errorf("asked %q", a.asked)
	}

	// a second run finds the entry and asks nothing about it
	e2, a2, out2 := testEnv(t, "n")
	e2.SSHDir = e.SSHDir
	e2.Reload = func() { sshx.UseConfigFile(cfg) }
	e2.Reload()
	e2.Run("cluster")
	if !strings.Contains(out2.String(), "cluster is there already: pp@login.example.org:2222") || len(a2.asked) != 1 {
		t.Errorf("second run asked %q:\n%s", a2.asked, out2)
	}
}

func TestSetupRejectsBadName(t *testing.T) {
	e, _, _ := testEnv(t)
	if err := e.Run("pp@cluster"); err == nil {
		t.Error("a name with @ was taken")
	}
}

// Without a key ssh-keygen is offered; with a key that has a passphrase and
// a running agent, ssh-add is offered.
func TestSetupKey(t *testing.T) {
	e, _, out := testEnv(t, "y")
	pub := newPub(t)
	var made string
	e.Keygen = func(p string) error {
		made = p
		return os.WriteFile(p+".pub", ssh.MarshalAuthorizedKey(pub), 0o644)
	}
	k, err := e.key("cluster")
	if err != nil || made != filepath.Join(e.SSHDir, "id_ed25519") || k == nil || !sshx.SameKey(k, pub) {
		t.Fatalf("key %v, err %v, made %q\n%s", k, err, made, out)
	}

	e.AgentKeys = func() ([]ssh.PublicKey, error) { return []ssh.PublicKey{pub}, nil }
	e.KeyFiles = func(string) []string { return []string{made} }
	out.Reset()
	if _, err := e.key("cluster"); err != nil || !strings.Contains(out.String(), "the ssh-agent holds the key") {
		t.Errorf("agent: %v\n%s", err, out)
	}

	// an IdentityFile without .pub: the public key comes from the private key
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	bak := filepath.Join(e.SSHDir, "id_ed25519.bak")
	os.WriteFile(bak, pem.EncodeToMemory(block), 0o600)
	e.KeyFiles = func(string) []string { return []string{bak, made} }
	k, err = e.key("cluster")
	if signer, _ := ssh.NewSignerFromKey(priv); err != nil || k == nil || !sshx.SameKey(k, signer.PublicKey()) {
		t.Errorf("key without .pub: %v %v\n%s", k, err, out)
	}
}

// The key goes into ~/.ssh/authorized_keys once. The demo server keeps no
// modes and cannot chmod a directory, so ~/.ssh exists and modes are not
// checked here.
func TestAuthorizedKeys(t *testing.T) {
	sc, err := demo.Client(false)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	pub, other := newPub(t), newPub(t)
	file, err := authorizedKeys(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Mkdir(path.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if there, err := hasKey(sc, file, pub); err != nil || there {
		t.Fatalf("no file yet: %v %v", there, err)
	}
	if err := addKey(sc, file, other); err != nil {
		t.Fatal(err)
	}
	if err := addKey(sc, file, pub); err != nil {
		t.Fatal(err)
	}
	if there, _ := hasKey(sc, file, pub); !there {
		t.Error("key not found after adding it")
	}
	f, err := sc.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if n := strings.Count(string(data), "\n"); n != 2 || !strings.HasSuffix(string(data), " ferry\n") {
		t.Errorf("authorized_keys:\n%s", data)
	}
}
