// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"
)

// Choice is one selectable interactive login method.
type Choice struct {
	ID    string
	Label string
	Note  string
}

// Prompter isolates terminal interaction from the login protocol so the flows
// can be tested without a TTY.
type Prompter interface {
	Choose(ctx context.Context, title string, choices []Choice) (string, error)
	ReadSecret(ctx context.Context, prompt string) (string, error)
	ReadLine(ctx context.Context, prompt string) (string, error)
	Printf(format string, args ...any)
}

// TerminalPrompter is the normal console implementation.
type TerminalPrompter struct {
	in  *bufio.Reader
	out io.Writer
	fd  int
}

func NewTerminalPrompter() *TerminalPrompter {
	return &TerminalPrompter{in: bufio.NewReader(os.Stdin), out: os.Stdout, fd: int(os.Stdin.Fd())}
}

func (p *TerminalPrompter) Choose(ctx context.Context, title string, choices []Choice) (string, error) {
	if len(choices) == 0 {
		return "", fmt.Errorf("no login methods are available")
	}
	p.Printf("\n%s\n", title)
	for i, choice := range choices {
		p.Printf("  %d. %s", i+1, choice.Label)
		if choice.Note != "" {
			p.Printf(" — %s", choice.Note)
		}
		p.Printf("\n")
	}
	for {
		line, err := p.ReadLine(ctx, fmt.Sprintf("Select [1-%d]: ", len(choices)))
		if err != nil {
			return "", err
		}
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err == nil && n >= 1 && n <= len(choices) {
			return choices[n-1].ID, nil
		}
		p.Printf("Enter a number between 1 and %d.\n", len(choices))
	}
}

func (p *TerminalPrompter) ReadLine(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.Printf("%s", prompt)
	line, err := p.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	if err == io.EOF && strings.TrimSpace(line) == "" {
		return "", io.EOF
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (p *TerminalPrompter) ReadSecret(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.Printf("%s", prompt)
	if term.IsTerminal(p.fd) {
		raw, err := term.ReadPassword(p.fd)
		p.Printf("\n")
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	line, err := p.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (p *TerminalPrompter) Printf(format string, args ...any) {
	_, _ = fmt.Fprintf(p.out, format, args...)
}
