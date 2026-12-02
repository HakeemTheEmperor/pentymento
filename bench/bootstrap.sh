#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

# Prepares a fresh Ubuntu 24.04 machine for the benchmarks (PRD 10.3):
# the local NVMe as the data disk, Postgres 17, MongoDB 8.0 as a one-member
# replica set, the reference tools (pgBackRest, WAL-G, Percona Backup for
# MongoDB), and a `bench` user that runs pentym. Run it once, as root:
#
#   sudo BENCH_NVME=/dev/nvme1n1 bash bench/bootstrap.sh
#
# BENCH_NVME is the instance-store device to format and mount at
# /mnt/nvme; leave it out to use /mnt/nvme on the existing disk (smoke runs).
# Everything installed is pinned below; bench/README.md lists it.

set -euo pipefail

PG_MAJOR=17
MONGO_SERIES=8.0
WALG_VERSION=v3.0.10
# The toolchain go.mod names, to build pentym and the harness.
GO_VERSION=1.26.11
DATA=/mnt/nvme

if [ "$(id -u)" -ne 0 ]; then
  echo "run as root: sudo $0" >&2
  exit 1
fi
. /etc/os-release
if [ "$ID" != ubuntu ] || [ "$VERSION_ID" != 24.04 ]; then
  echo "bench/bootstrap.sh is written for Ubuntu 24.04, not $PRETTY_NAME" >&2
  exit 1
fi

export DEBIAN_FRONTEND=noninteractive
# Downloads and apt retry: one dropped connection must not end the run.
echo 'Acquire::Retries "5";' >/etc/apt/apt.conf.d/80-bench-retries
apt-get update -q
apt-get install -y -q curl gnupg ca-certificates lsb-release xfsprogs nvme-cli jq make tmux

# fetch downloads $2 to $1, retrying on any failure.
fetch() {
  curl -fsSL --retry 5 --retry-all-errors --retry-delay 5 --connect-timeout 20 -o "$1" "$2"
}

# The data disk.
if [ -n "${BENCH_NVME:-}" ]; then
  if ! mountpoint -q "$DATA"; then
    mkfs.xfs -f "$BENCH_NVME"
    mkdir -p "$DATA"
    mount -o noatime "$BENCH_NVME" "$DATA"
  fi
fi
mkdir -p "$DATA"

# Postgres from PGDG, with pgBackRest from the same repository.
install -d /usr/share/postgresql-common/pgdg
fetch /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main" \
  >/etc/apt/sources.list.d/pgdg.list

# MongoDB 8.0, with the Database Tools and mongosh.
fetch /tmp/mongodb-server.asc "https://www.mongodb.org/static/pgp/server-$MONGO_SERIES.asc"
gpg --batch --yes --dearmor -o "/usr/share/keyrings/mongodb-server-$MONGO_SERIES.gpg" /tmp/mongodb-server.asc
echo "deb [arch=amd64,arm64 signed-by=/usr/share/keyrings/mongodb-server-$MONGO_SERIES.gpg] https://repo.mongodb.org/apt/ubuntu noble/mongodb-org/$MONGO_SERIES multiverse" \
  >"/etc/apt/sources.list.d/mongodb-org-$MONGO_SERIES.list"

# Percona Backup for MongoDB.
fetch /tmp/percona-release.deb https://repo.percona.com/apt/percona-release_latest.generic_all.deb
apt-get install -y -q /tmp/percona-release.deb
percona-release enable pbm release

apt-get update -q
apt-get install -y -q "postgresql-$PG_MAJOR" "postgresql-client-$PG_MAJOR" pgbackrest \
  mongodb-org mongodb-database-tools mongodb-mongosh percona-backup-mongodb

# WAL-G, the release build for Ubuntu 24.04.
arch=$(dpkg --print-architecture)
walg_arch=$([ "$arch" = arm64 ] && echo aarch64 || echo amd64)
fetch /tmp/wal-g.tar.gz "https://github.com/wal-g/wal-g/releases/download/$WALG_VERSION/wal-g-pg-24.04-$walg_arch.tar.gz"
tar -xzf /tmp/wal-g.tar.gz -C /tmp
install -m 0755 "/tmp/wal-g-pg-24.04-$walg_arch" /usr/local/bin/wal-g

# Go, to build pentym and the harness.
fetch /tmp/go.tar.gz "https://go.dev/dl/go$GO_VERSION.linux-$arch.tar.gz"
rm -rf /usr/local/go && tar -xzf /tmp/go.tar.gz -C /usr/local
ln -sf /usr/local/go/bin/go /usr/local/bin/go

# The bench user runs pentym: Postgres side instances refuse root.
id bench >/dev/null 2>&1 || useradd --create-home --shell /bin/bash bench
install -d -o bench -g bench "$DATA/bench"

# Postgres: one cluster on the data disk, with the benchmark settings.
systemctl stop postgresql || true
if ! pg_lsclusters -h | awk '{print $2}' | grep -qx bench; then
  install -d -o postgres -g postgres "$DATA/pg"
  pg_createcluster "$PG_MAJOR" bench -d "$DATA/pg/data" -p 5432 -- --data-checksums
fi
# Memory settings follow the machine: a quarter of it for shared_buffers
# and for MongoDB's cache, which is the 16 GB the configs name on the
# documented machine's 64 GB.
mem_mb=$(awk '/MemTotal/ {print int($2 / 1024)}' /proc/meminfo)
sed -e "s/^shared_buffers = .*/shared_buffers = $((mem_mb / 4))MB/"     -e "s/^effective_cache_size = .*/effective_cache_size = $((mem_mb * 3 / 4))MB/"     "$(dirname "$0")/configs/postgresql.conf" >"/etc/postgresql/$PG_MAJOR/bench/conf.d/bench.conf"
chmod 0644 "/etc/postgresql/$PG_MAJOR/bench/conf.d/bench.conf"
cat >"/etc/postgresql/$PG_MAJOR/bench/pg_hba.conf" <<'EOF'
local   all          all                         peer
host    all          all          127.0.0.1/32   scram-sha-256
host    replication  all          127.0.0.1/32   scram-sha-256
EOF
pg_dropcluster --stop "$PG_MAJOR" main 2>/dev/null || true
pg_ctlcluster "$PG_MAJOR" bench start
install -d -o postgres -g postgres /var/lib/pgbackrest /var/log/pgbackrest

# MongoDB: a one-member replica set with authentication, on the data disk.
systemctl stop mongod || true
install -d -o mongodb -g mongodb "$DATA/mongo"
if [ ! -f /etc/mongod.keyfile ]; then
  openssl rand -base64 756 >/etc/mongod.keyfile
  chown mongodb:mongodb /etc/mongod.keyfile
  chmod 0400 /etc/mongod.keyfile
fi
cache_gb=$(( mem_mb / 4096 > 0 ? mem_mb / 4096 : 1 ))
sed -e "s/cacheSizeGB: .*/cacheSizeGB: $cache_gb/" -e "s#/mnt/nvme#$DATA#" "$(dirname "$0")/configs/mongod.conf" >/etc/mongod.conf
chmod 0644 /etc/mongod.conf
systemctl enable --now mongod

echo "bootstrap done. Next: copy bench/bench.env.example to bench/bench.env, set the bucket, then: sudo make bench-setup bench"
