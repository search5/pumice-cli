// Package prompt asks the user plain numbered questions on a terminal: no cursor control, so it
// works over SSH and in any terminal. Questions go to the writer given to New (stderr, in the tool).
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

var (
	ErrCancelled    = errors.New("취소했습니다")
	ErrTooManyTries = errors.New("올바른 번호를 입력하지 않아 중단했습니다")
)

const maxTries = 3

type Prompter struct {
	in  *bufio.Reader
	out io.Writer
}

func New(in io.Reader, out io.Writer) *Prompter {
	return &Prompter{in: bufio.NewReader(in), out: out}
}

func (p *Prompter) line() (string, bool) {
	s, err := p.in.ReadString('\n')
	if err != nil && s == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// Choose lists items with numbers and returns the index of the one picked. An empty answer, "q" or
// the end of input cancels.
func (p *Prompter) Choose(title string, items []string) (int, error) {
	fmt.Fprintln(p.out, title)
	for i, it := range items {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, it)
	}
	for try := 0; try < maxTries; try++ {
		fmt.Fprint(p.out, "번호를 입력하세요(취소: q): ")
		ans, ok := p.line()
		if !ok || ans == "" || strings.EqualFold(ans, "q") {
			fmt.Fprintln(p.out)
			return 0, ErrCancelled
		}
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(items) {
			return n - 1, nil
		}
		fmt.Fprintf(p.out, "올바른 번호가 아닙니다(1~%d).\n", len(items))
	}
	return 0, ErrTooManyTries
}

// Confirm asks a yes/no question; only an explicit yes returns true.
func (p *Prompter) Confirm(question string) (bool, error) {
	fmt.Fprintf(p.out, "%s [y/N]: ", question)
	ans, ok := p.line()
	if !ok {
		fmt.Fprintln(p.out)
		return false, nil
	}
	switch strings.ToLower(ans) {
	case "y", "yes", "예":
		return true, nil
	}
	return false, nil
}

// Ask reads one line of text. An empty answer cancels.
func (p *Prompter) Ask(question string) (string, error) {
	fmt.Fprintf(p.out, "%s: ", question)
	ans, ok := p.line()
	if !ok || ans == "" {
		fmt.Fprintln(p.out)
		return "", ErrCancelled
	}
	return ans, nil
}
