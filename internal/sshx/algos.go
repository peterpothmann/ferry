package sshx

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// algorithmList applies an OpenSSH algorithm setting to the defaults:
//
//	"a,b"   exactly these
//	"+a,b"  defaults plus these
//	"-a,b"  defaults without these (wildcards allowed)
//	"^a,b"  these first, then the remaining defaults
//
// Algorithms ferry does not implement are dropped. An empty spec returns
// nil, which means "library defaults".
func algorithmList(spec string, defaults, known []string) ([]string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	op := spec[0]
	if op == '+' || op == '-' || op == '^' {
		spec = spec[1:]
	} else {
		op = '='
	}
	var names []string
	for _, n := range strings.Split(spec, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	isKnown := func(n string) bool { return slices.Contains(known, n) }

	var out []string
	switch op {
	case '=':
		for _, n := range names {
			if isKnown(n) {
				out = append(out, n)
			}
		}
	case '+':
		out = slices.Clone(defaults)
		for _, n := range names {
			if isKnown(n) && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	case '^':
		for _, n := range names {
			if isKnown(n) {
				out = append(out, n)
			}
		}
		for _, d := range defaults {
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	case '-':
		for _, d := range defaults {
			drop := false
			for _, pat := range names {
				if ok, _ := path.Match(pat, d); ok {
					drop = true
				}
			}
			if !drop {
				out = append(out, d)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("none of %q is supported by ferry", spec)
	}
	return out, nil
}

func knownCiphers() []string {
	return append(ssh.SupportedAlgorithms().Ciphers, ssh.InsecureAlgorithms().Ciphers...)
}

func knownMACs() []string {
	return append(ssh.SupportedAlgorithms().MACs, ssh.InsecureAlgorithms().MACs...)
}

// applyAlgorithms copies Ciphers, MACs and KexAlgorithms for the host from
// ~/.ssh/config. Some clusters need them, e.g. against "Corrupted MAC on
// input" errors.
func applyAlgorithms(cfg *ssh.ClientConfig, alias string) error {
	sup, insecure := ssh.SupportedAlgorithms(), ssh.InsecureAlgorithms()
	settings := []struct {
		key      string
		defaults []string
		known    []string
		target   *[]string
	}{
		{"Ciphers", sup.Ciphers, append(sup.Ciphers, insecure.Ciphers...), &cfg.Ciphers},
		{"MACs", sup.MACs, append(sup.MACs, insecure.MACs...), &cfg.MACs},
		{"KexAlgorithms", sup.KeyExchanges, append(sup.KeyExchanges, insecure.KeyExchanges...), &cfg.KeyExchanges},
	}
	for _, s := range settings {
		list, err := algorithmList(sshConfig.Get(alias, s.key), s.defaults, s.known)
		if err != nil {
			return fmt.Errorf("~/.ssh/config %s for %s: %w", s.key, alias, err)
		}
		*s.target = list
	}
	return nil
}
