// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package instance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
	"github.com/HakeemTheEmperor/pentymento/internal/toolrun"
)

// Container labels that identify pentym's side instances, so leftovers of
// a crashed run can be found and removed.
const (
	labelRunID     = "pentym.run-id"
	labelOwnerPID  = "pentym.owner-pid"
	labelOwnerHost = "pentym.owner-host"
	labelEngine    = "pentym.engine"
)

// Docker runs side instances in containers from the official images,
// postgres:<major> and mongo:<version>, with the data directory mounted
// (SDD 4.3). It drives the docker CLI through the tool runner.
type Docker struct{ env *Env }

// NewDocker returns the Docker provider.
func NewDocker(env *Env) *Docker { return &Docker{env: env} }

// Name is "docker".
func (*Docker) Name() string { return "docker" }

// docker runs a docker command and returns its trimmed stdout.
func (d *Docker) docker(ctx context.Context, runID string, files []*toolrun.SecretFile, args ...string) (string, error) {
	bin, err := d.env.lookPath(exe("docker"))
	if err != nil {
		return "", errors.New("the docker command is not on PATH")
	}
	var out bytes.Buffer
	err = d.env.Runner.Run(ctx, &toolrun.Cmd{Tool: "docker", Path: bin, Args: args, Stdout: &out, RunID: runID, Files: files})
	return strings.TrimSpace(out.String()), err
}

// ServerVersion returns the Docker daemon's version, or why it cannot be
// reached.
func (d *Docker) ServerVersion(ctx context.Context) (string, error) {
	v, err := d.docker(ctx, "", nil, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		var ee *toolrun.ExitError
		if errors.As(err, &ee) {
			return "", errors.New("the Docker daemon is not reachable; start Docker or check that this user may use it")
		}
		return "", err
	}
	return v, nil
}

// images and container paths per engine.
var dockerEngines = map[string]struct {
	image, dataPath string
	port            int
}{
	Postgres: {"postgres", "/var/lib/postgresql/data", 5432},
	MongoDB:  {"mongo", "/data/db", 27017},
}

type dockerInstance struct {
	d       *Docker
	spec    Spec
	name    string
	conn    Conn
	once    sync.Once
	stopErr error
}

func (i *dockerInstance) Conn() Conn { return i.conn }

// LastOutput returns the container's last lines of output (docker logs
// writes the server's stdout and stderr to its own).
func (i *dockerInstance) LastOutput(ctx context.Context) string {
	bin, err := i.d.env.lookPath(exe("docker"))
	if err != nil {
		return ""
	}
	var out bytes.Buffer
	var lines []string
	_ = i.d.env.Runner.Run(ctx, &toolrun.Cmd{
		Tool: "docker", Path: bin, RunID: i.spec.RunID, Stdout: &out,
		Args:     []string{"logs", "--tail", "30", i.name},
		OnStderr: func(l string) { lines = append(lines, l) },
	})
	return strings.TrimSpace(out.String() + "\n" + strings.Join(lines, "\n"))
}

// Start runs a container over spec.DataDir. An empty data directory gets
// a superuser with a random password that never appears on a command
// line: the Postgres image creates it from an owner-only --env-file, and
// for MongoDB pentym creates it once mongod is up. The port is
// published on 127.0.0.1 only. On Linux the container runs as pentym's
// user, so the data files stay pentym's.
func (d *Docker) Start(ctx context.Context, spec Spec) (Instance, error) {
	eng, ok := dockerEngines[spec.Engine]
	if !ok {
		return nil, fmt.Errorf("unknown engine %q", spec.Engine)
	}
	if _, err := d.ServerVersion(ctx); err != nil {
		return nil, err
	}
	empty, err := emptyDir(spec.DataDir)
	if err != nil {
		return nil, err
	}
	inst := &dockerInstance{d: d, spec: spec, name: "pentym-" + spec.RunID + "-" + spec.Engine,
		conn: Conn{Host: "127.0.0.1", User: superuser}}
	args := []string{"run", "--detach", "--name", inst.name,
		"--label", labelRunID + "=" + spec.RunID,
		"--label", labelOwnerPID + "=" + strconv.Itoa(os.Getpid()),
		"--label", labelOwnerHost + "=" + d.env.Host,
		"--label", labelEngine + "=" + spec.Engine,
		"--publish", "127.0.0.1::" + strconv.Itoa(eng.port),
		"--volume", spec.DataDir + ":" + eng.dataPath,
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	}
	var files []*toolrun.SecretFile
	if empty {
		inst.conn.Password = newPassword()
	}
	if empty && spec.Engine == Postgres {
		envFile, err := toolrun.WriteSecretFile(d.env.Runner.SecretDir, ".env", initEnv(inst.conn.Password))
		if err != nil {
			return nil, err
		}
		files = append(files, envFile)
		args = append(args, "--env-file", envFile.Path)
	}
	if spec.Engine == Postgres {
		args = append(args, "--env", "PGDATA="+eng.dataPath)
	}
	args = append(args, eng.image+":"+spec.Version)
	if empty && spec.Engine == MongoDB {
		// Not the image's MONGO_INITDB_ROOT_* variables: with them its
		// entrypoint starts mongod to create the user, stops it and
		// starts it again, and the second start can fail with "Address
		// already in use" (exit code 48). One mongod, with
		// authentication on, and the user created after it is up.
		args = append(args, "--auth", "--bind_ip_all")
	}
	fail := func(err error) (Instance, error) {
		_ = inst.Stop(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("docker %s %s: %w", spec.Engine, spec.Version, err)
	}
	if _, err := d.docker(ctx, spec.RunID, files, args...); err != nil {
		return fail(err)
	}
	addr, err := d.docker(ctx, spec.RunID, nil, "port", inst.name, strconv.Itoa(eng.port)+"/tcp")
	if err != nil {
		return fail(err)
	}
	first, _, _ := strings.Cut(addr, "\n")
	_, portText, err := net.SplitHostPort(first)
	if err != nil {
		return fail(fmt.Errorf("docker port %s: %q", inst.name, first))
	}
	if inst.conn.Port, err = strconv.Atoi(portText); err != nil {
		return fail(err)
	}
	if !empty {
		return inst, nil // access is the engine's to arrange
	}
	if spec.Engine == MongoDB {
		if err := inst.createMongoUser(ctx); err != nil {
			return fail(fmt.Errorf("%w; see docker logs %s", err, inst.name))
		}
	}
	if err := awaitReady(ctx, spec, inst.conn); err != nil {
		return fail(fmt.Errorf("%w; see docker logs %s", err, inst.name))
	}
	return inst, nil
}

// initEnv is the --env-file content that makes the Postgres image create
// the superuser.
func initEnv(pw secrets.Secret) secrets.Secret {
	b := append([]byte(nil), "POSTGRES_USER="+superuser+"\nPOSTGRES_PASSWORD="...)
	b = append(b, pw.Expose()...)
	b = append(b, '\n')
	s := secrets.New(b)
	clear(b)
	return s
}

// createMongoUser creates the superuser through the localhost exception,
// from mongosh inside the container: a connection through the published
// port does not come from localhost. The script, with the password, goes
// on mongosh's stdin, never on a command line. mongosh reading stdin does
// not report a failed command in its exit code, so only the login after
// it proves the user exists. Once it exists, createUser fails and the
// login succeeds, so a retry after a lost reply succeeds too.
func (i *dockerInstance) createMongoUser(ctx context.Context) error {
	bin, err := i.d.env.lookPath(exe("docker"))
	if err != nil {
		return errors.New("the docker command is not on PATH")
	}
	return waitFor(ctx, readyTimeout, func(ctx context.Context) error {
		script := mongoUserScript(i.conn.Password)
		defer script.Clear()
		err := i.d.env.Runner.Run(ctx, &toolrun.Cmd{Tool: "docker", Path: bin, RunID: i.spec.RunID,
			Args:  []string{"exec", "--interactive", i.name, "mongosh", "--quiet", "--norc"},
			Stdin: bytes.NewReader(script.Expose()), Stdout: io.Discard})
		if _, lerr := mongoVersion(ctx, i.conn); lerr != nil {
			return secrets.ScrubError(errors.Join(err, lerr), i.conn.Password)
		}
		return nil
	})
}

// mongoUserScript is the mongosh script that creates the superuser.
func mongoUserScript(pw secrets.Secret) secrets.Secret {
	quoted, _ := json.Marshal(string(pw.Expose())) // a string always marshals
	b := append([]byte(nil), `db.getSiblingDB("admin").createUser({user: "`+superuser+`", pwd: `...)
	b = append(b, quoted...)
	b = append(b, `, roles: ["root"]})`+"\n"...)
	clear(quoted)
	s := secrets.New(b)
	clear(b)
	return s
}

// Stop stops the container gently, then removes it. The data directory is
// left to the caller.
func (i *dockerInstance) Stop(ctx context.Context) error {
	i.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout+10*time.Second)
		defer cancel()
		_, _ = i.d.docker(ctx, i.spec.RunID, nil, "stop", "--time", strconv.Itoa(int(stopTimeout.Seconds())), i.name)
		_, err := i.d.docker(ctx, i.spec.RunID, nil, "rm", "--force", "--volumes", i.name)
		var ee *toolrun.ExitError
		if errors.As(err, &ee) && containerGone(ee) {
			err = nil
		}
		i.stopErr = err
	})
	return i.stopErr
}

// containerGone reports whether docker failed because the container does
// not exist, which for removal is success.
func containerGone(ee *toolrun.ExitError) bool {
	for _, l := range ee.Stderr {
		if strings.Contains(strings.ToLower(l), "no such container") {
			return true
		}
	}
	return false
}

// leftovers removes containers this host started for owners that are no
// longer running. It returns how many it removed.
func (d *Docker) leftovers(ctx context.Context) (int, error) {
	out, err := d.docker(ctx, "", nil, "ps", "--all", "--filter", "label="+labelOwnerHost+"="+d.env.Host,
		"--format", `{{.ID}} {{.Label "`+labelOwnerPID+`"}}`)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		id, pidText, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidText)
		if err == nil && (pid == os.Getpid() || toolrun.PIDAlive(pid)) {
			continue
		}
		if _, err := d.docker(ctx, "", nil, "rm", "--force", "--volumes", id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
