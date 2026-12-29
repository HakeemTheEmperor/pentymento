// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tcmongodb "github.com/testcontainers/testcontainers-go/modules/mongodb"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Environment variables that select the engine versions under test.
const (
	EnvPostgres = "PENTYM_TEST_POSTGRES"
	EnvMongoDB  = "PENTYM_TEST_MONGODB"
)

// Supported versions (PRD 6.1). Each is the image tag used for the container.
var (
	AllPostgresVersions = []string{"16", "17", "18"}
	AllMongoDBVersions  = []string{"7.0", "8.0", "9.0"}
)

// replicaSetName is the name of the single-node MongoDB replica set.
const replicaSetName = "rs0"

// startTimeout bounds how long a container may take to start and become ready.
const startTimeout = 5 * time.Minute

// PostgresVersions returns the Postgres major versions to test, from
// PENTYM_TEST_POSTGRES or, when unset, every supported version.
func PostgresVersions() []string {
	return versionsFromEnv(EnvPostgres, AllPostgresVersions)
}

// MongoDBVersions returns the MongoDB versions to test, from
// PENTYM_TEST_MONGODB or, when unset, every supported version.
func MongoDBVersions() []string {
	return versionsFromEnv(EnvMongoDB, AllMongoDBVersions)
}

func versionsFromEnv(name string, all []string) []string {
	v, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(v) == "" {
		return append([]string(nil), all...)
	}
	var out []string
	for _, f := range strings.Split(v, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// Postgres is a running Postgres container.
type Postgres struct {
	// Version is the image tag the container was started from.
	Version string
	// ConnString is a libpq connection URL for the superuser. It contains
	// a random test password and must not be logged.
	ConnString string

	container *tcpostgres.PostgresContainer
}

// Exec runs a command inside the container and returns its output; a
// non-zero exit code fails the test.
func (p *Postgres) Exec(t testing.TB, cmd ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code, r, err := p.container.Exec(ctx, cmd, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("exec %v: %v", cmd, err)
	}
	out, _ := io.ReadAll(r)
	if code != 0 {
		t.Fatalf("exec %v: exit code %d: %s", cmd, code, out)
	}
	return string(out)
}

// ExecContext runs a command inside the container until it ends or ctx
// does, and returns its exit code and output. Unlike Exec it does not fail
// the test, so it suits a load run in the background.
func (p *Postgres) ExecContext(ctx context.Context, cmd ...string) (int, string, error) {
	return execContext(ctx, p.container, cmd)
}

func execContext(ctx context.Context, c testcontainers.Container, cmd []string) (int, string, error) {
	code, r, err := c.Exec(ctx, cmd, tcexec.Multiplexed())
	if err != nil {
		return code, "", err
	}
	out, _ := io.ReadAll(r)
	return code, string(out), nil
}

// Psql runs a script with psql inside the container, as the superuser,
// stopping at the first error, and returns its output. The script may hold
// psql meta-commands such as \connect.
func (p *Postgres) Psql(t testing.TB, script string) string {
	t.Helper()
	return p.Exec(t, "sh", "-c", `printf '%s' "$0" | psql -X -q -v ON_ERROR_STOP=1 -U pentym_test -d pentym_test -f -`, script)
}

// InternalAddr is the server's host:port for other containers.
func (p *Postgres) InternalAddr(t testing.TB) string {
	t.Helper()
	return internalAddr(t, p.container, "5432")
}

// CopyFile copies a file of the host into the container.
func (p *Postgres) CopyFile(t testing.TB, from, to string, mode int64) {
	t.Helper()
	copyFile(t, p.container, from, to, mode)
}

func copyFile(t testing.TB, c testcontainers.Container, from, to string, mode int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.CopyFileToContainer(ctx, from, to, mode); err != nil {
		t.Fatalf("copy %s into the container: %v", from, err)
	}
}

// StartPostgres starts a Postgres container of the given major version and
// stops it when the test finishes.
func StartPostgres(t testing.TB, version string, opts ...testcontainers.ContainerCustomizer) *Postgres {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	opts = append([]testcontainers.ContainerCustomizer{tcpostgres.WithDatabase("pentym_test"),
		tcpostgres.WithUsername("pentym_test"), tcpostgres.WithPassword(randomPassword(t)), tcpostgres.BasicWaitStrategies()}, opts...)
	c, err := tcpostgres.Run(ctx, "postgres:"+version, opts...)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start postgres:%s: %v", version, err)
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres:%s connection string: %v", version, err)
	}
	return &Postgres{Version: version, ConnString: dsn, container: c}
}

// MongoDB is a running MongoDB server: a single-node replica set, or a
// standalone server from StartMongoDBStandalone.
type MongoDB struct {
	// Version is the image tag the container was started from.
	Version string
	// URI is the connection string for the server, logged in as its root
	// user: the server enforces authorization.
	URI string
	// TargetURI is URI without the user and password, as a pentym target
	// configures it.
	TargetURI string
	// ReplicaSet is the replica set name; empty for a standalone.
	ReplicaSet string

	container *tcmongodb.MongoDBContainer
	password  string
}

// InternalAddr is the server's host:port for other containers.
func (m *MongoDB) InternalAddr(t testing.TB) string {
	t.Helper()
	return internalAddr(t, m.container, "27017")
}

// ExecContext is Postgres.ExecContext for the MongoDB container, which
// holds mongodump and mongorestore.
func (m *MongoDB) ExecContext(ctx context.Context, cmd ...string) (int, string, error) {
	return execContext(ctx, m.container, cmd)
}

// CopyFile copies a file of the host into the container.
func (m *MongoDB) CopyFile(t testing.TB, from, to string, mode int64) {
	t.Helper()
	copyFile(t, m.container, from, to, mode)
}

// ReadFile reads a file of the container.
func (m *MongoDB) ReadFile(t testing.TB, path string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	rc, err := m.container.CopyFileFromContainer(ctx, path)
	if err != nil {
		t.Fatalf("read %s in the container: %v", path, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %s in the container: %v", path, err)
	}
	return b
}

// Mongosh runs a script with mongosh inside the container, logged in as
// the root user, and returns its output; an error in the script fails the
// test.
func (m *MongoDB) Mongosh(t testing.TB, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := m.MongoshContext(ctx, script)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// MongoshContext is Mongosh returning an error instead of failing the
// test, for callers that are not the test's goroutine.
func (m *MongoDB) MongoshContext(ctx context.Context, script string) (string, error) {
	uri := "mongodb://root:" + m.password + "@localhost:27017/admin?directConnection=true"
	code, r, err := m.container.Exec(ctx, []string{"mongosh", "--quiet", uri, "--eval", script}, tcexec.Multiplexed())
	if err != nil {
		return "", fmt.Errorf("mongosh: %w", err)
	}
	out, _ := io.ReadAll(r)
	if code != 0 {
		return "", fmt.Errorf("mongosh: exit code %d: %s", code, out)
	}
	return string(out), nil
}

// StartMongoDB starts a MongoDB container of the given version as a
// single-node replica set and stops it when the test finishes.
func StartMongoDB(t testing.TB, version string, opts ...testcontainers.ContainerCustomizer) *MongoDB {
	t.Helper()
	return startReplicaSet(t, version, opts...)
}

// StartMongoDBSmallOplog starts a single-node replica set like StartMongoDB
// whose oplog holds only about sizeMB megabytes, so tests can make it roll
// over.
func StartMongoDBSmallOplog(t testing.TB, version string, sizeMB int) *MongoDB {
	t.Helper()
	return startReplicaSet(t, version, testcontainers.WithCmdArgs("--oplogSize", strconv.Itoa(sizeMB)))
}

func startReplicaSet(t testing.TB, version string, opts ...testcontainers.ContainerCustomizer) *MongoDB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	// A keyfile turns authentication on; with no user given, the module
	// initiates the replica set through the localhost exception.
	opts = append([]testcontainers.ContainerCustomizer{tcmongodb.WithReplicaSet(replicaSetName), withKeyFile()}, opts...)
	c, err := tcmongodb.Run(ctx, "mongo:"+version, opts...)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start mongo:%s: %v", version, err)
	}
	uri, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("mongo:%s connection string: %v", version, err)
	}
	uri, err = withDirectConnection(uri)
	if err != nil {
		t.Fatalf("mongo:%s connection string: %v", version, err)
	}
	password := randomPassword(t)
	uri = createRoot(ctx, t, version, c, uri, password)
	return &MongoDB{Version: version, URI: uri, TargetURI: withoutUser(t, uri), ReplicaSet: replicaSetName, container: c, password: password}
}

// The keyfile, and the entrypoint that writes it before handing over to
// the image's own.
const (
	mongoKeyFile    = "/tmp/pentym-test-keyfile"
	mongoEntrypoint = "/tmp/pentym-test-entrypoint.sh"
)

// withKeyFile starts mongod with a new keyfile, which a replica set needs
// for authentication.
func withKeyFile() testcontainers.CustomizeRequestOption {
	script := "#!/bin/bash\nset -euo pipefail\n" +
		"openssl rand -base64 756 > " + mongoKeyFile + "\n" +
		"chown mongodb:mongodb " + mongoKeyFile + "\nchmod 400 " + mongoKeyFile + "\n" +
		"exec docker-entrypoint.sh \"$@\"\n"
	return func(req *testcontainers.GenericContainerRequest) error {
		for _, o := range []testcontainers.CustomizeRequestOption{
			testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(script), ContainerFilePath: mongoEntrypoint, FileMode: 0o755}),
			testcontainers.WithEntrypoint(mongoEntrypoint),
			testcontainers.WithCmdArgs("--keyFile", mongoKeyFile),
		} {
			if err := o(req); err != nil {
				return err
			}
		}
		return nil
	}
}

// StartMongoDBStandalone starts a MongoDB container of the given version as
// a standalone server, with no replica set and so no oplog, and stops it
// when the test finishes.
func StartMongoDBStandalone(t testing.TB, version string) *MongoDB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := tcmongodb.Run(ctx, "mongo:"+version, testcontainers.WithCmdArgs("--auth"))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start mongo:%s: %v", version, err)
	}
	uri, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("mongo:%s connection string: %v", version, err)
	}
	password := randomPassword(t)
	uri = createRoot(ctx, t, version, c, uri, password)
	return &MongoDB{Version: version, URI: uri, TargetURI: withoutUser(t, uri), container: c, password: password}
}

// createRoot creates the root user through the localhost exception, from
// mongosh in the container, and returns uri with its credentials. Not the
// image's MONGO_INITDB_ROOT_* variables: with them its entrypoint starts
// mongod to create the user, stops it and starts it again, and the second
// start can fail with "Address already in use" (exit code 48). Only a
// login from the host proves the user exists: mongosh's exit code does
// not, and a replica set takes a moment to elect itself primary, which
// createUser needs.
func createRoot(ctx context.Context, t testing.TB, version string, c testcontainers.Container, uri, password string) string {
	t.Helper()
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("mongo:%s connection string: %v", version, err)
	}
	u.User = url.UserPassword("root", password)
	uri = u.String()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(2 * time.Second))
	if err != nil {
		t.Fatalf("mongo:%s client: %v", version, err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	create := `db.getSiblingDB("admin").createUser({user: "root", pwd: "` + password + `", roles: ["root"]})`
	var last error
	for ctx.Err() == nil {
		_, _, _ = execContext(ctx, c, []string{"mongosh", "--quiet", "--norc", "--eval", create})
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		last = client.Ping(pctx, nil)
		cancel()
		if last == nil {
			return uri
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	t.Fatalf("mongo:%s: no login as root: %v", version, last)
	return ""
}

// withoutUser removes the user and password from a MongoDB URI.
func withoutUser(t testing.TB, uri string) string {
	t.Helper()
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the connection string: %v", err)
	}
	u.User = nil
	return u.String()
}

// withDirectConnection sets directConnection=true on a MongoDB URI. The
// replica set member advertises its container address, which the host cannot
// reach under Docker Desktop (Windows, macOS); a direct connection uses the
// mapped port instead. The server is still a replica set member with an
// oplog.
func withDirectConnection(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("directConnection", "true")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func randomPassword(t testing.TB) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random password: %v", err)
	}
	return hex.EncodeToString(b)
}
