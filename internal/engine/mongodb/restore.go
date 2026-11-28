// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
	"github.com/HakeemTheEmperor/pentymento/internal/instance"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// errRestoreExited stops the snapshot reader once mongorestore exits.
var errRestoreExited = errors.New("mongorestore exited")

// Restore starts an empty side instance of the snapshot's release and
// loads the snapshot into it with mongorestore, streaming the archive to
// its stdin (SDD 6.4 step 4). A replica-set snapshot is loaded with
// --oplogReplay, so the instance holds the data as of the snapshot's
// consistent point. With req.Point set, the stored oplog after the
// snapshot is then replayed to just before the point (step 5).
func (e *Engine) Restore(ctx context.Context, req engine.RestoreRequest, start engine.StartFunc) (instance.Instance, *engine.Reached, error) {
	pitr := req.Point != (engine.Point{})
	if pitr {
		if req.Backup.End == "" {
			return nil, nil, errors.New("the snapshot was taken from a standalone server, which has no oplog to replay")
		}
		if _, err := pointStop(req.Point); err != nil {
			return nil, nil, err
		}
	}
	parts := strings.SplitN(req.Backup.EngineVersion, ".", 3)
	if len(parts) < 2 {
		return nil, nil, fmt.Errorf("the snapshot's MongoDB version %q is not understood", req.Backup.EngineVersion)
	}
	inst, err := start(ctx, parts[0]+"."+parts[1], req.DataDir)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (instance.Instance, *engine.Reached, error) {
		_ = inst.Stop(context.WithoutCancel(ctx))
		return nil, nil, err
	}
	if err := e.restoreArchive(ctx, inst.Conn(), req); err != nil {
		return fail(err)
	}
	reached := &engine.Reached{Position: req.Backup.End}
	if pitr {
		if reached, err = e.replay(ctx, inst.Conn(), req); err != nil {
			return fail(err)
		}
	}
	return inst, reached, nil
}

// restoreArchive loads the snapshot's archive into the side instance.
func (e *Engine) restoreArchive(ctx context.Context, c instance.Conn, req engine.RestoreRequest) error {
	args := []string{"--archive", "--stopOnError"}
	if req.Backup.Start != "" {
		args = append(args, "--oplogReplay")
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := req.Archives.Archive(ctx, ArchiveName, pw)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	runErr := e.mongorestore(ctx, c, pr, args...)
	// Unblock the reader if mongorestore stopped before the end.
	_ = pr.CloseWithError(errRestoreExited)
	readErr := <-done
	if runErr != nil {
		return runErr
	}
	// mongorestore succeeded, so it read the whole archive; bytes after the
	// archive's end are of no account.
	if readErr != nil && !errors.Is(readErr, errRestoreExited) {
		return fmt.Errorf("read the snapshot: %w", readErr)
	}
	return nil
}

// mongorestore runs mongorestore against a side instance as its
// superuser, with args after the connection options.
func (e *Engine) mongorestore(ctx context.Context, c instance.Conn, stdin io.Reader, args ...string) error {
	cmd, err := e.sideCmd("mongorestore", c, args...)
	if err != nil {
		return err
	}
	cmd.Stdin = stdin
	return e.Runner.Run(ctx, cmd)
}

// sideCmd prepares a database tool to connect to a side instance as its
// superuser, with args after the connection options. The password goes
// in a --config file, never in the arguments.
func (e *Engine) sideCmd(tool string, c instance.Conn, args ...string) (*toolrun.Cmd, error) {
	bin, err := e.findTool(tool)
	if err != nil {
		return nil, err
	}
	conf := toolrun.MongoConfig(c.Password)
	f, err := toolrun.WriteSecretFile(e.Runner.SecretDir, ".yaml", conf)
	conf.Clear()
	if err != nil {
		return nil, err
	}
	uri := "mongodb://" + net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) + "/?directConnection=true&authSource=admin"
	return &toolrun.Cmd{
		Tool: tool, Path: bin, RunID: e.RunID,
		Args:    append([]string{"--uri=" + uri, "--username=" + c.User, "--config=" + f.Path}, args...),
		Files:   []*toolrun.SecretFile{f},
		Secrets: []secrets.Secret{c.Password},
	}, nil
}
