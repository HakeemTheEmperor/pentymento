// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rssOf reads a process's resident set from /proc, in bytes; 0 when it
// cannot.
func rssOf(pid int) int64 {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status") // #nosec G304 -- /proc
	if err != nil {
		return 0
	}
	return parseVMRSS(string(b))
}

// parseVMRSS reads the VmRSS line of /proc/<pid>/status.
func parseVMRSS(status string) int64 {
	for _, line := range strings.Split(status, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "VmRSS:" {
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			return kb * 1024
		}
	}
	return 0
}

// pidsOf lists the processes running a command name.
func pidsOf(ctx context.Context, name string) []int {
	out, err := must(ctx, Cmd{Name: "pgrep", Args: []string{"-x", name}})
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(out) {
		if p, err := strconv.Atoi(f); err == nil {
			pids = append(pids, p)
		}
	}
	return pids
}

// rssSampler records the largest resident set of the processes named
// name while it runs, sampling every 200 ms. It is for tools whose work
// happens in a long-running daemon (pbm-agent), where the command run
// says nothing about memory.
type rssSampler struct {
	mu   sync.Mutex
	peak int64
	stop chan struct{}
	done chan struct{}
}

func sampleRSS(ctx context.Context, name string) *rssSampler {
	s := &rssSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			var sum int64
			for _, p := range pidsOf(ctx, name) {
				sum += rssOf(p)
			}
			s.mu.Lock()
			s.peak = max(s.peak, sum)
			s.mu.Unlock()
			select {
			case <-s.stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return s
}

// Peak stops sampling and returns the largest total seen.
func (s *rssSampler) Peak() int64 {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}
