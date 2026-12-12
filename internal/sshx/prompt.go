package sshx

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

// TermPrompter asks on the terminal. It is used before the TUI starts.
type TermPrompter struct {
	in *bufio.Reader
}

func NewTermPrompter() *TermPrompter { return &TermPrompter{in: bufio.NewReader(os.Stdin)} }

func (p *TermPrompter) Password(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func (p *TermPrompter) Note(text string) { fmt.Fprintln(os.Stderr, text) }

func (p *TermPrompter) Line(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	s, err := p.in.ReadString('\n')
	return strings.TrimSpace(s), err
}
