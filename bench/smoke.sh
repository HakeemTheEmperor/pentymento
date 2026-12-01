#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

# A local S3-compatible bucket for SCALE=small runs: MinIO over TLS, in
# Docker, with its self-signed certificate trusted system-wide, since
# pgBackRest speaks only TLS to S3 and pentym allows plain http only on
# loopback. It writes bench/bench.env. Run as root, after bootstrap.sh:
#
#   sudo bash bench/smoke.sh && sudo make bench-setup bench SCALE=small
#
# The published numbers come from AWS S3 instead (bench/README.md).

set -euo pipefail

# The image the integration tests use (internal/devtools/dbtest/minio.go).
IMAGE=cgr.dev/chainguard/minio@sha256:b9b1cce81a4a6cc9bf250e68d621cc0b9fb8ed15aefe18fcd1840525eab6a81a
DIR=${BENCH_DATA:-/mnt/nvme}/bench/minio
HERE=$(cd "$(dirname "$0")" && pwd)

if [ "$(id -u)" -ne 0 ]; then
  echo "run as root: sudo $0" >&2
  exit 1
fi
mkdir -p "$DIR/certs" "$DIR/data"
if [ ! -f "$DIR/certs/public.crt" ]; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=127.0.0.1" \
    -addext "subjectAltName=IP:127.0.0.1,DNS:localhost" \
    -keyout "$DIR/certs/private.key" -out "$DIR/certs/public.crt"
  cp "$DIR/certs/public.crt" /usr/local/share/ca-certificates/pentym-bench-minio.crt
  update-ca-certificates
fi
chown -R 65532:65532 "$DIR"
if [ ! -f "$DIR/password" ]; then
  openssl rand -hex 16 >"$DIR/password"
  chmod 0600 "$DIR/password"
fi
password=$(cat "$DIR/password")
docker rm -f pentym-bench-minio >/dev/null 2>&1 || true
docker run -d --name pentym-bench-minio --network host \
  -v "$DIR/certs:/certs:ro" -v "$DIR/data:/data" \
  -e MINIO_ROOT_USER=bench -e MINIO_ROOT_PASSWORD="$password" \
  "$IMAGE" server /data --certs-dir /certs --address 127.0.0.1:9000 >/dev/null

cat >"$HERE/bench.env" <<EOF
# Written by bench/smoke.sh: a local MinIO for SCALE=small runs.
BENCH_S3_BUCKET=pentym-bench
BENCH_S3_REGION=us-east-1
BENCH_S3_ENDPOINT=https://127.0.0.1:9000
BENCH_S3_PATH_STYLE=true
AWS_ACCESS_KEY_ID=bench
AWS_SECRET_ACCESS_KEY=$password
EOF
chmod 0600 "$HERE/bench.env"

for _ in $(seq 60); do
  if curl -sf https://127.0.0.1:9000/minio/health/ready >/dev/null; then
    break
  fi
  sleep 1
done
make -C "$HERE/.." bench-build >/dev/null
set -a && . "$HERE/bench.env" && set +a
"${BENCH_DATA:-/mnt/nvme}/bench/harness" mkbucket
echo "MinIO is up at https://127.0.0.1:9000; bench/bench.env is written."
