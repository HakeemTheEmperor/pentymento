// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/kardianos/service"
)

// UnderWindowsSCM reports whether the Windows service manager started this
// process, so it must answer the service manager rather than wait for
// signals.
func UnderWindowsSCM() bool { return runtime.GOOS == "windows" && !service.Interactive() }

// program runs the agent under the Windows service manager: Start runs
// it, Stop cancels it and waits for its graceful stop.
type program struct {
	run   func(ctx context.Context) error
	wait  time.Duration
	stop  context.CancelFunc
	done  chan struct{}
	onErr func(error)
}

func (p *program) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.stop, p.done = cancel, make(chan struct{})
	go func() {
		defer close(p.done)
		err := p.run(ctx)
		if ctx.Err() == nil {
			// The agent stopped on its own: exit non-zero so the service
			// manager's recovery actions restart it.
			if err != nil && p.onErr != nil {
				p.onErr(err)
			}
			os.Exit(1)
		}
	}()
	return nil
}

func (p *program) Stop(service.Service) error {
	p.stop()
	select {
	case <-p.done:
	case <-time.After(p.wait):
	}
	return nil
}

// RunUnderSCM runs the agent as a Windows service until the service
// manager stops it, giving it wait to stop gracefully. onErr is told why
// the agent stopped by itself, before the process exits.
func RunUnderSCM(spec Spec, run func(ctx context.Context) error, wait time.Duration, onErr func(error)) error {
	s, err := service.New(&program{run: run, wait: wait, onErr: onErr}, kardianosConfig(spec))
	if err != nil {
		return err
	}
	return s.Run()
}
