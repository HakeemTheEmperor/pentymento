#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

# Prepares a Linux host to record the demo (docs/demo/README.md): Postgres
# with pgbench's tables in the database app and a MongoDB replica set, in
# Docker; pentym's roles and users; the service user; a config at
# /etc/pentym/config.yaml whose secrets are files in /etc/pentym/secrets;
# and a stand-in Slack webhook. Run it as root from the repository root,
# with pentym in /usr/local/bin. Running it again starts over.
set -euo pipefail

PG_VERSION=${PG_VERSION:-17}
MONGO_VERSION=${MONGO_VERSION:-8.0}
S=/etc/pentym/secrets
REPO=/var/lib/pentym/demo-repo
SLACK_OUT=/tmp/pentym-demo-slack.txt

command -v pentym >/dev/null || { echo "install pentym first: go build -o /usr/local/bin/pentym ./cmd/pentym" >&2; exit 1; }

# Start over.
systemctl stop pentym 2>/dev/null || true
pentym agent uninstall 2>/dev/null || true
docker rm -f pentym-demo-pg pentym-demo-mg >/dev/null 2>&1 || true
pkill -f demoslack 2>/dev/null || true
rm -rf "$REPO" "$S" /etc/pentym/config.yaml "$SLACK_OUT"

# The service user, as pentym agent install creates it, so it can own the
# secrets and the repository before the install.
id pentym >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /var/lib/pentym --shell /usr/sbin/nologin pentym
install -d -m 0755 /var/lib/pentym
install -d -o pentym -g pentym -m 0700 "$REPO"
install -d -o pentym -g pentym -m 0700 "$S"

# Example passphrases, shown in the recording; database passwords are
# random.
secret() { printf '%s' "$2" >"$S/$1"; chown pentym:pentym "$S/$1"; chmod 0600 "$S/$1"; }
secret key1 "demo passphrase one"
secret key2 "demo passphrase two"
secret agent-key "demo agent passphrase"
for n in pg-super pg-backup pg-repl pg-restore mg-backup mg-restore; do secret "$n" "$(openssl rand -hex 16)"; done
secret slack-url "http://127.0.0.1:8099/"

# Postgres, with replication allowed from the host.
docker run -d --name pentym-demo-pg -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD="$(cat $S/pg-super)" "postgres:$PG_VERSION" >/dev/null
until docker exec pentym-demo-pg pg_isready -q -U postgres 2>/dev/null; do sleep 1; done
sleep 2 # the image restarts the server once after its first start
until docker exec pentym-demo-pg pg_isready -q -U postgres 2>/dev/null; do sleep 1; done
psql() { docker exec -i pentym-demo-pg psql -X -q -v ON_ERROR_STOP=1 -U postgres "$@"; }
docker exec pentym-demo-pg sh -c "echo 'host replication all all scram-sha-256' >>\"\$PGDATA/pg_hba.conf\""
psql -c "SELECT pg_reload_conf()" >/dev/null
psql -c "CREATE DATABASE app"
{
	pentym init --print-sql --database app | grep -v '^\\password'
	echo "ALTER ROLE pentym_backup PASSWORD '$(cat $S/pg-backup)';"
	echo "ALTER ROLE pentym_repl PASSWORD '$(cat $S/pg-repl)';"
	echo "ALTER ROLE pentym_restore PASSWORD '$(cat $S/pg-restore)';"
} | psql -d app
docker exec pentym-demo-pg pgbench -i -q -s 10 -U postgres app

# MongoDB, a single-node replica set, with pentym's users and something to
# lose.
docker run -d --name pentym-demo-mg -p 127.0.0.1:27017:27017 "mongo:$MONGO_VERSION" --replSet rs0 --bind_ip_all >/dev/null
mongosh() { docker exec -i pentym-demo-mg mongosh --quiet "$@"; }
until mongosh --eval 'db.runCommand({ping: 1}).ok' >/dev/null 2>&1; do sleep 1; done
mongosh --eval 'rs.initiate({_id: "rs0", members: [{_id: 0, host: "127.0.0.1:27017"}]})' >/dev/null
until [ "$(mongosh --eval 'db.hello().isWritablePrimary')" = true ]; do sleep 1; done
users=$(pentym init --print-mongo)
users=${users/'user: "pentym_backup", pwd: passwordPrompt()'/"user: \"pentym_backup\", pwd: \"$(cat $S/mg-backup)\""}
users=${users/'user: "pentym_restore", pwd: passwordPrompt()'/"user: \"pentym_restore\", pwd: \"$(cat $S/mg-restore)\""}
mongosh --eval "$users" >/dev/null
mongosh --eval 'db.getSiblingDB("shop").orders.insertMany(Array.from({length: 1000}, (_, i) => ({_id: i, note: "order " + i}))).insertedIds.length' >/dev/null

# The config.
install -d -m 0755 /etc/pentym
cat >/etc/pentym/config.yaml <<EOF
repository:
  path: $REPO
  key: file:$S/agent-key
notify:
  channels:
    team-slack:
      type: slack
      url: file:$S/slack-url
targets:
  demo-pg:
    engine: postgres
    host: 127.0.0.1
    port: 5432
    database: app
    sslmode: disable
    fast_checkpoint: true
    credentials:
      backup: {user: pentym_backup, password: file:$S/pg-backup}
      replication: {user: pentym_repl, password: file:$S/pg-repl}
      restore: {user: pentym_restore, password: file:$S/pg-restore}
  demo-mg:
    engine: mongodb
    uri: mongodb://127.0.0.1:27017/?replicaSet=rs0&directConnection=true
    credentials:
      backup: {user: pentym_backup, password: file:$S/mg-backup}
      restore: {user: pentym_restore, password: file:$S/mg-restore}
EOF
chmod 0600 /etc/pentym/config.yaml

# The stand-in Slack webhook.
go build -o /tmp/demoslack ./internal/devtools/demoslack
nohup /tmp/demoslack -listen 127.0.0.1:8099 -out "$SLACK_OUT" >/tmp/demoslack.log 2>&1 &

echo "ready: record with vhs docs/demo/demo.tape"
