// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package cliout

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestAsk(t *testing.T) {
	var stderr bytes.Buffer
	p := &Printer{Stderr: &stderr, Interactive: true}
	p.SetStdin(strings.NewReader("\n/srv/repo\n"))
	if got, err := p.Ask("repository", "/var/lib/pentym"); err != nil || got != "/var/lib/pentym" {
		t.Errorf("default = %q, %v", got, err)
	}
	if got, err := p.Ask("repository", ""); err != nil || got != "/srv/repo" {
		t.Errorf("answer = %q, %v", got, err)
	}
	if stderr.String() != "repository [/var/lib/pentym]: repository: " {
		t.Errorf("stderr = %q", stderr.String())
	}
	p.Interactive = false
	if _, err := p.Ask("q", ""); !errors.Is(err, ErrNotInteractive) {
		t.Errorf("not interactive: %v", err)
	}
}

func TestChoose(t *testing.T) {
	var stderr bytes.Buffer
	p := &Printer{Stderr: &stderr, Interactive: true}
	p.SetStdin(strings.NewReader("\n3\nx\n2\n"))
	if got, err := p.Choose("where?", []string{"here", "there"}, 0); err != nil || got != 0 {
		t.Errorf("default = %d, %v", got, err)
	}
	if got, err := p.Choose("where?", []string{"here", "there"}, 0); err != nil || got != 1 {
		t.Errorf("after two bad answers = %d, %v", got, err)
	}
	if !strings.Contains(stderr.String(), "where?\n  1. here\n  2. there\nchoose 1-2 [1]: ") || !strings.Contains(stderr.String(), `"x" is not one of 1-2`) {
		t.Errorf("stderr = %q", stderr.String())
	}
}
