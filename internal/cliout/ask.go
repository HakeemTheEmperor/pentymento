// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package cliout

import (
	"fmt"
	"strconv"
	"strings"
)

// Ask asks a question on stderr and returns the answer, or def when the
// answer is empty. It returns ErrNotInteractive when there is no terminal.
// It is for answers that are not secret: they are echoed.
//
//	repository location [/var/lib/pentym/repository]:
func (p *Printer) Ask(question, def string) (string, error) {
	if !p.Interactive {
		return "", ErrNotInteractive
	}
	if def != "" {
		_, _ = fmt.Fprintf(p.Stderr, "%s [%s]: ", question, def)
	} else {
		_, _ = fmt.Fprintf(p.Stderr, "%s: ", question)
	}
	answer, err := p.readLine()
	if err != nil {
		return "", err
	}
	if answer == "" {
		return def, nil
	}
	return answer, nil
}

// Choose asks a question with numbered options on stderr and returns the
// index of the one chosen; an empty answer chooses def. It asks again
// after an answer that is not one of the numbers, and returns
// ErrNotInteractive when there is no terminal.
//
//	where does pentym run?
//	  1. on the database host
//	  2. on a separate backup host
//	choose 1-2 [1]:
func (p *Printer) Choose(question string, options []string, def int) (int, error) {
	if !p.Interactive {
		return 0, ErrNotInteractive
	}
	_, _ = fmt.Fprintln(p.Stderr, question)
	for i, o := range options {
		_, _ = fmt.Fprintf(p.Stderr, "  %d. %s\n", i+1, o)
	}
	for range 5 {
		answer, err := p.Ask(fmt.Sprintf("choose 1-%d", len(options)), strconv.Itoa(def+1))
		if err != nil {
			return 0, err
		}
		if n, err := strconv.Atoi(strings.TrimSpace(answer)); err == nil && n >= 1 && n <= len(options) {
			return n - 1, nil
		}
		_, _ = fmt.Fprintf(p.Stderr, "%q is not one of 1-%d\n", answer, len(options))
	}
	return 0, fmt.Errorf("no choice made for %q", question)
}
