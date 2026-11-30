// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build !windows

package service

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"strconv"
)

// Elevated reports whether this process runs as root.
func (RealSystem) Elevated() bool { return os.Geteuid() == 0 }

// UserExists reports whether the account exists.
func (RealSystem) UserExists(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}

func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed system tools with our own arguments
}

// chown gives path to the user and its primary group.
func chown(path, name string) error {
	u, err := user.Lookup(name)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	return os.Chown(path, uid, gid)
}
