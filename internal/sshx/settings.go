package sshx

import (
	"bytes"
	"errors"
	"os"

	"github.com/kevinburke/ssh_config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// sshConfig reads ~/.ssh/config once, ReloadConfig reads it again.
var sshConfig = ssh_config.DefaultUserSettings

// ReloadConfig reads ~/.ssh/config again, e.g. after ferry setup added a
// host to it.
func ReloadConfig() { sshConfig = &ssh_config.UserSettings{} }

// Configured reports whether ~/.ssh/config has a HostName for alias.
func Configured(alias string) bool { return sshConfig.Get(alias, "HostName") != "" }

// ProxyJump returns the jump hosts configured for alias, "" = none.
func ProxyJump(alias string) string {
	if j := sshConfig.Get(alias, "ProxyJump"); j != "none" {
		return j
	}
	return ""
}

// KeyFiles returns the private key files ferry tries for alias: the
// IdentityFile entries, then id_ed25519, id_ecdsa and id_rsa in ~/.ssh,
// the ones that exist.
func KeyFiles(alias string) []string { return identityFiles(alias) }

// KeyEncrypted reports whether the key file needs a passphrase.
func KeyEncrypted(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_, err = ssh.ParsePrivateKey(data)
	var pme *ssh.PassphraseMissingError
	return errors.As(err, &pme)
}

// AgentKeys lists the keys the SSH agent holds. An error means there is no
// agent to ask (on Windows: the ssh-agent service does not run).
func AgentKeys() ([]ssh.PublicKey, error) {
	conn, err := dialAgent()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	keys, err := agent.NewClient(conn).List()
	if err != nil {
		return nil, err
	}
	out := make([]ssh.PublicKey, len(keys))
	for i, k := range keys {
		out[i] = k
	}
	return out, nil
}

// SameKey reports whether a and b are the same public key.
func SameKey(a, b ssh.PublicKey) bool { return bytes.Equal(a.Marshal(), b.Marshal()) }

// UseConfigFile reads path instead of ~/.ssh/config, for tests.
func UseConfigFile(path string) {
	sshConfig = &ssh_config.UserSettings{}
	sshConfig.ConfigFinder(func() string { return path })
}

// LocalUser is the user name on this computer, without the Windows domain.
func LocalUser() string { return localUser() }
