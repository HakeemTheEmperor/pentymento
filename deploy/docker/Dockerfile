# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi
#
# The pentym image (PRD 7.14): the agent, as a non-root user, with the
# client tools backups need: PostgreSQL 18 client (works against 16 to 18
# servers) and the MongoDB Database Tools. Restores and verify start side
# instances, which need server binaries or Docker: run them on a host with
# those, not in this image.
#
# Build for amd64 and arm64 from the repository root:
#   docker buildx build -f deploy/docker/Dockerfile --platform linux/amd64,linux/arm64 \
#     --build-arg VERSION=1.0.0 -t pentym:1.0.0 .

ARG GO_VERSION=1.26
ARG MONGO_VERSION=8.0

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/pentym ./cmd/pentym

# mongodump and mongorestore, for this platform, from the official image.
FROM mongo:${MONGO_VERSION} AS mongotools

FROM debian:bookworm-slim
ARG VERSION=dev
ARG PG_CLIENT=18
LABEL org.opencontainers.image.title="pentym" \
      org.opencontainers.image.description="Pentymento: continuous backups of PostgreSQL and MongoDB" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/HakeemTheEmperor/pentymento" \
      org.opencontainers.image.version="${VERSION}"

RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg libgssapi-krb5-2 tzdata; \
    install -d /usr/share/postgresql-common/pgdg; \
    curl -fsSL -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc; \
    echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt bookworm-pgdg main" \
      > /etc/apt/sources.list.d/pgdg.list; \
    apt-get update; \
    apt-get install -y --no-install-recommends "postgresql-client-${PG_CLIENT}"; \
    apt-get purge -y curl gnupg; \
    apt-get autoremove -y; \
    rm -rf /var/lib/apt/lists/*; \
    groupadd --system --gid 65532 pentym; \
    useradd --system --uid 65532 --gid 65532 --no-create-home --home-dir /var/lib/pentym --shell /usr/sbin/nologin pentym; \
    install -d -o 65532 -g 65532 -m 0700 /var/lib/pentym /var/cache/pentym; \
    install -d -m 0755 /etc/pentym

COPY --from=mongotools /usr/bin/mongodump /usr/bin/mongorestore /usr/local/bin/
COPY --from=build /out/pentym /usr/local/bin/pentym

# Fail the build here if a tool cannot run on this base.
RUN mongodump --version && pg_dump --version && pentym --version

# The config is mounted at /etc/pentym/config.yaml; work_dir defaults to
# /var/cache/pentym/work, writable by the agent's user only.
ENV PENTYM_CONFIG=/etc/pentym/config.yaml \
    XDG_CACHE_HOME=/var/cache \
    HOME=/var/lib/pentym
USER 65532:65532
WORKDIR /var/lib/pentym
EXPOSE 9187
ENTRYPOINT ["pentym"]
CMD ["agent"]
