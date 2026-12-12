// Package setup walks through what ferry needs for a server, in the terminal
// before the file manager starts: an entry in ~/.ssh/config, an SSH key, the
// key in the ssh-agent and on the server, and a check of what the server
// offers (tmux, SLURM, quota).
package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ferry/internal/sshx"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Env is what the setup talks to. Run fills it with the real terminal, files
// and programs, tests with fakes.
type Env struct {
	Pr     sshx.Prompter
	Out    io.Writer
	SSHDir string // ~/.ssh

	KeyFiles  func(alias string) []string
	AgentKeys func() ([]ssh.PublicKey, error)
	Keygen    func(path string) error // ssh-keygen -t ed25519 -f path
	AgentAdd  func(path string) error // ssh-add path
	Dial      func(t sshx.Target) (*ssh.Client, error)
	Reload    func() // read ~/.ssh/config again
}

// Run sets up alias ("" = ask for a name).
func Run(alias string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	pr := sshx.NewTermPrompter()
	e := &Env{
		Pr: pr, Out: os.Stderr, SSHDir: filepath.Join(home, ".ssh"),
		KeyFiles: sshx.KeyFiles, AgentKeys: sshx.AgentKeys,
		Keygen: func(p string) error {
			return interactive("ssh-keygen", "-t", "ed25519", "-f", p)
		},
		AgentAdd: func(p string) error { return interactive("ssh-add", p) },
		Dial:     func(t sshx.Target) (*ssh.Client, error) { return sshx.Dial(t, pr) },
		Reload:   sshx.ReloadConfig,
	}
	return e.Run(alias)
}

// interactive runs a program on this terminal, it may ask questions.
func interactive(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%s is not installed. On Windows: Settings > System > Optional features > OpenSSH Client", name)
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (e *Env) say(format string, a ...any) { fmt.Fprintf(e.Out, format+"\n", a...) }

func (e *Env) step(n int, title string) { e.say("\n%d. %s", n, title) }

// ask returns the answer, or def for an empty one.
func (e *Env) ask(question, def string) (string, error) {
	q := question
	if def != "" {
		q += " [" + def + "]"
	}
	a, err := e.Pr.Line(q + ": ")
	if err != nil {
		return "", err
	}
	if a = strings.TrimSpace(a); a == "" {
		return def, nil
	}
	return a, nil
}

// yes asks a question that Enter answers with yes.
func (e *Env) yes(question string) (bool, error) {
	a, err := e.Pr.Line(question + " [Y/n]: ")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "", "y", "yes", "j", "ja":
		return true, nil
	}
	return false, nil
}

// Run goes through the steps. Each step says what it found and what it did.
func (e *Env) Run(alias string) error {
	e.say("ferry setup: a server in 4 steps. Enter takes the value in [brackets].")
	var err error
	if alias == "" {
		if alias, err = e.ask("Short name for the server, you start ferry with it (e.g. cluster)", ""); err != nil {
			return err
		}
		if alias == "" {
			return errors.New("no name given")
		}
	}
	if strings.ContainsAny(alias, " @:/\\") {
		return fmt.Errorf("%q: the name must not contain spaces, @, : or slashes", alias)
	}

	e.step(1, "Entry in "+filepath.Join(e.SSHDir, "config"))
	if err := e.hostEntry(alias); err != nil {
		return err
	}
	t := sshx.Resolve(alias)

	e.step(2, "SSH key on this computer")
	pub, err := e.key(alias)
	if err != nil {
		return err
	}

	e.step(3, "Connect to "+t.User+"@"+t.Addr())
	if j := sshx.ProxyJump(alias); j != "" {
		e.say("   through %s", j)
	}
	c, err := e.Dial(t)
	if err != nil {
		e.say("   The connection failed: %v", err)
		e.say("   Check the host name, and whether the server needs a VPN. Run ferry setup %s again after that.", alias)
		return errors.New("setup stopped")
	}
	defer c.Close()
	e.say("   connected")
	if pub != nil {
		if err := e.keyOnServer(c, pub, alias); err != nil {
			e.say("   The key could not be put on the server: %v", err)
		}
	}

	e.step(4, "What "+alias+" offers")
	e.serverTools(c)

	e.say("\nReady. Start with:  ferry %s", alias)
	return nil
}

// hostEntry finds alias in ~/.ssh/config or adds it there.
func (e *Env) hostEntry(alias string) error {
	if sshx.Configured(alias) {
		t := sshx.Resolve(alias)
		e.say("   %s is there already: %s@%s", alias, t.User, t.Addr())
		if j := sshx.ProxyJump(alias); j != "" {
			e.say("   through %s", j)
		}
		e.say("   To change it, edit the file. Each Host block holds the settings of one server.")
		return nil
	}
	e.say("   %s is not there yet. The entry lets ssh, scp, VS Code and ferry find the server by its name.", alias)
	h := hostBlock{alias: alias}
	var err error
	if h.hostName, err = e.ask("   Address of the server (e.g. login.cluster.example.org)", ""); err != nil {
		return err
	}
	if h.hostName == "" {
		return errors.New("no address given")
	}
	if h.user, err = e.ask("   Your user name on the server", sshx.LocalUser()); err != nil {
		return err
	}
	if h.port, err = e.ask("   Port", "22"); err != nil {
		return err
	}
	e.say("   Some clusters are only reachable through a gateway host (ProxyJump).")
	if h.jump, err = e.ask("   Gateway, empty = none", ""); err != nil {
		return err
	}
	if err := appendHost(filepath.Join(e.SSHDir, "config"), h); err != nil {
		return err
	}
	e.Reload()
	e.say("   added:\n%s", indent(h.String(), "   "))
	return nil
}

type hostBlock struct{ alias, hostName, user, port, jump string }

func (h hostBlock) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Host %s\n    HostName %s\n", h.alias, h.hostName)
	if h.user != "" {
		fmt.Fprintf(&b, "    User %s\n", h.user)
	}
	if h.port != "" && h.port != "22" {
		fmt.Fprintf(&b, "    Port %s\n", h.port)
	}
	if h.jump != "" {
		fmt.Fprintf(&b, "    ProxyJump %s\n", h.jump)
	}
	return b.String()
}

// appendHost adds the block at the end of the file, after an empty line,
// with the line endings the file uses.
func appendHost(file string, h hostBlock) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	nl := "\n"
	if bytes.Contains(old, []byte("\r\n")) || (len(old) == 0 && runtime.GOOS == "windows") {
		nl = "\r\n"
	}
	var add strings.Builder
	if len(old) > 0 {
		if !bytes.HasSuffix(old, []byte("\n")) {
			add.WriteString(nl)
		}
		add.WriteString(nl)
	}
	add.WriteString(strings.ReplaceAll(h.String(), "\n", nl))
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(add.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func indent(s, by string) string {
	return by + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+by)
}

// key finds the key ferry logs in with, offers to create one and to put it
// into the ssh-agent. It returns the public key, nil if there is none.
func (e *Env) key(alias string) (ssh.PublicKey, error) {
	files := e.KeyFiles(alias)
	if len(files) == 0 {
		e.say("   There is no SSH key yet. With a key ferry logs in without your password.")
		ok, err := e.yes("   Create one now with ssh-keygen?")
		if err != nil {
			return nil, err
		}
		if !ok {
			e.say("   No key: ferry asks for the password at each start.")
			return nil, nil
		}
		e.say("   ssh-keygen asks for a passphrase that protects the key. Enter = none.")
		p := filepath.Join(e.SSHDir, "id_ed25519")
		if err := e.Keygen(p); err != nil {
			return nil, err
		}
		files = []string{p}
	}
	var file string
	var pub ssh.PublicKey
	for _, f := range files { // the first key whose public part can be read
		if k, err := readPub(f); err == nil {
			file, pub = f, k
			break
		}
		e.say("   %s: the public key cannot be read (no %s.pub), the next key", f, filepath.Base(f))
	}
	if pub == nil {
		e.say("   No key with a public part, ferry cannot put one on the server.")
		return nil, nil
	}
	e.say("   key: %s (%s)", file, pub.Type())

	agentKeys, agentErr := e.AgentKeys()
	switch {
	case agentErr != nil && runtime.GOOS == "windows":
		e.say("   The ssh-agent service does not run. It keeps the key unlocked, so a passphrase is typed once per login.")
		e.say("   To start it, once, in a PowerShell as administrator:")
		e.say("       Get-Service ssh-agent | Set-Service -StartupType Automatic; Start-Service ssh-agent")
	case agentErr != nil:
		e.say("   No ssh-agent found (SSH_AUTH_SOCK). Without it ferry asks for the passphrase of the key.")
	case slicesContains(agentKeys, pub):
		e.say("   the ssh-agent holds the key")
	case sshx.KeyEncrypted(file):
		ok, err := e.yes("   The key has a passphrase. Add it to the ssh-agent, so it is typed only once?")
		if err != nil {
			return nil, err
		}
		if ok {
			if err := e.AgentAdd(file); err != nil {
				e.say("   %v", err)
			}
		}
	}
	return pub, nil
}

func slicesContains(keys []ssh.PublicKey, k ssh.PublicKey) bool {
	for _, x := range keys {
		if sshx.SameKey(x, k) {
			return true
		}
	}
	return false
}

// readPub reads the public key from the .pub file next to the private key,
// or from the private key itself: an unencrypted one holds it, and so does an
// encrypted key in the OpenSSH format.
func readPub(private string) (ssh.PublicKey, error) {
	if b, err := os.ReadFile(private + ".pub"); err == nil {
		k, _, _, _, err := ssh.ParseAuthorizedKey(bytes.TrimSpace(b))
		return k, err
	}
	data, err := os.ReadFile(private)
	if err != nil {
		return nil, err
	}
	s, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return s.PublicKey(), nil
	}
	var pme *ssh.PassphraseMissingError
	if errors.As(err, &pme) && pme.PublicKey != nil {
		return pme.PublicKey, nil
	}
	return nil, err
}

// keyOnServer puts pub into ~/.ssh/authorized_keys on the server if it is not
// there yet.
func (e *Env) keyOnServer(c *ssh.Client, pub ssh.PublicKey, alias string) error {
	sc, err := sftp.NewClient(c)
	if err != nil {
		return err
	}
	defer sc.Close()
	file, err := authorizedKeys(sc)
	if err != nil {
		return err
	}
	there, err := hasKey(sc, file, pub)
	if err != nil {
		return err
	}
	if there {
		e.say("   the server knows your key, ferry logs in without a password")
		return nil
	}
	ok, err := e.yes("   Put your key on " + alias + ", so ferry logs in without a password from now on?")
	if err != nil || !ok {
		return err
	}
	if err := addKey(sc, file, pub); err != nil {
		return err
	}
	e.say("   added to %s on %s", file, alias)
	return nil
}

// authorizedKeys is ~/.ssh/authorized_keys on the server. An SFTP session
// starts in the home directory.
func authorizedKeys(sc *sftp.Client) (string, error) {
	home, err := sc.Getwd()
	if err != nil {
		return "", err
	}
	return path.Join(home, ".ssh", "authorized_keys"), nil
}

func hasKey(sc *sftp.Client, file string, pub ssh.PublicKey) (bool, error) {
	f, err := sc.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return false, err
	}
	for len(data) > 0 {
		k, _, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			break
		}
		if sshx.SameKey(k, pub) {
			return true, nil
		}
		data = rest
	}
	return false, nil
}

// addKey appends pub to ~/.ssh/authorized_keys, creates ~/.ssh with mode 700
// and the file with mode 600 if needed: sshd ignores a file others can write.
func addKey(sc *sftp.Client, file string, pub ssh.PublicKey) error {
	dir := path.Dir(file)
	if _, err := sc.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := sc.Mkdir(dir); err != nil {
			return err
		}
		if err := sc.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	var old []byte
	if f, err := sc.Open(file); err == nil {
		old, err = io.ReadAll(f)
		f.Close()
		if err != nil {
			return err
		}
	}
	// written at the end instead of O_APPEND, which not every SFTP server has
	f, err := sc.OpenFile(file, os.O_WRONLY|os.O_CREATE)
	if err != nil {
		return err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " ferry\n"
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		line = "\n" + line
	}
	if _, err := f.WriteAt([]byte(line), int64(len(old))); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return sc.Chmod(file, 0o600)
}

// tools ferry uses on a server, and what each one gives.
var tools = []struct{ names, gives, missing string }{
	{"tmux", "server shells keep running when ferry closes (Ctrl+k) or the connection breaks",
		"server shells end with ferry and with a break of the connection"},
	{"squeue sbatch scancel", "Ctrl+b lists your SLURM jobs", "no SLURM, Ctrl+b does not work here"},
	{"du", "Ctrl+u shows directory sizes", "Ctrl+u walks the directories over SFTP, slower"},
}

// serverTools looks for the programs in a login shell, where module systems
// and .bashrc have set PATH.
func (e *Env) serverTools(c *ssh.Client) {
	var names []string
	for _, t := range tools {
		names = append(names, strings.Fields(t.names)...)
	}
	found, err := lookPath(c, names)
	if err != nil {
		e.say("   could not ask the server: %v", err)
		return
	}
	for _, t := range tools {
		first := strings.Fields(t.names)[0]
		if found[first] {
			e.say("   ✓ %s: %s", first, t.gives)
		} else {
			e.say("   – %s not found: %s", first, t.missing)
		}
	}
}

func lookPath(c *ssh.Client, names []string) (map[string]bool, error) {
	s, err := c.NewSession()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out bytes.Buffer
	s.Stdout = &out
	cmd := "bash -lc 'for p in " + strings.Join(names, " ") + "; do command -v $p >/dev/null && echo $p; done' </dev/null"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(cmd) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		return nil, errors.New("no answer within 20 s")
	}
	var exit *ssh.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, err
	}
	found := map[string]bool{}
	for _, l := range strings.Fields(out.String()) {
		found[l] = true
	}
	return found, nil
}
