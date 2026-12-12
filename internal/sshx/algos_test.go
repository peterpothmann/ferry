package sshx

import (
	"reflect"
	"testing"
)

func TestAlgorithmList(t *testing.T) {
	defaults := []string{"chacha20-poly1305@openssh.com", "aes128-ctr", "aes256-ctr"}
	known := append(defaults, "aes128-cbc")
	cases := []struct {
		spec string
		want []string
	}{
		{"", nil},
		{"aes256-ctr", []string{"aes256-ctr"}},
		{"aes256-ctr, unknown-cipher", []string{"aes256-ctr"}},
		{"+aes128-cbc", []string{"chacha20-poly1305@openssh.com", "aes128-ctr", "aes256-ctr", "aes128-cbc"}},
		{"-chacha20*", []string{"aes128-ctr", "aes256-ctr"}},
		{"^aes256-ctr", []string{"aes256-ctr", "chacha20-poly1305@openssh.com", "aes128-ctr"}},
	}
	for _, c := range cases {
		got, err := algorithmList(c.spec, defaults, known)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, %v want %v", c.spec, got, err, c.want)
		}
	}
	if _, err := algorithmList("only-unknown", defaults, known); err == nil {
		t.Error("unsupported-only list accepted")
	}
}

// The settings of a real cluster must be supported.
func TestClusterAlgorithmsSupported(t *testing.T) {
	var cfg = struct{ c, m []string }{}
	var err error
	if cfg.c, err = algorithmList("aes256-ctr", nil, knownCiphers()); err != nil {
		t.Error(err)
	}
	if cfg.m, err = algorithmList("hmac-sha2-256", nil, knownMACs()); err != nil {
		t.Error(err)
	}
}
