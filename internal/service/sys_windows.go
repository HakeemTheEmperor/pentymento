// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package service

import (
	"context"
	"os/exec"

	"golang.org/x/sys/windows"
)

// Elevated reports whether this process runs as an elevated
// administrator.
func (RealSystem) Elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// UserExists is true: the service's virtual account exists once the
// service does.
func (RealSystem) UserExists(string) bool { return true }

func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed system tools with our own arguments
}

// chown is not used on Windows: access is granted with icacls.
func chown(string, string) error { return nil }
