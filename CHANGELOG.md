# Changelog

Notable changes to Pentymento, newest first. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html): from 1.0.0 on, commands, flags, configuration keys, exit codes, `--json` output and the repository format change incompatibly only in a new major version.

The release pipeline publishes each version's section as its GitHub release notes.

## [Unreleased]

## [1.0.0]

The first release: point-in-time recovery and undo-DROP for self-hosted Postgres and MongoDB, in one binary, `pentym`.

### Postgres 16, 17 and 18

- Snapshots with the native `BASE_BACKUP` protocol, streamed into the repository in constant memory, with `pg_basebackup` as the fallback.
- Continuous WAL capture from a physical replication slot by the agent, which survives `kill -9`, resumes without gaps and reports any gap it cannot fill.
- Event detection from WAL: `DROP TABLE`, `TRUNCATE` and `DROP DATABASE`, with table rewrites not mistaken for drops.
- `pentym restore --at`, `--xid` and `--before-event` into a side instance, then the table loaded back under a safe name; `--mode=rewind` restores the whole cluster.
- Slot-lag monitoring with warning and critical alerts.

### MongoDB 7.0, 8.0 and 9.0

- Snapshots with `mongodump --oplog`, on replica sets and standalone servers.
- Oplog tailing by the agent on replica sets, which survives `kill -9` and detects rollover gaps.
- Event detection: `drop`, `dropDatabase`, `renameCollection` and bulk deletes.
- `pentym restore --at` and `--before-event` into a side instance, then the collection loaded back under a safe name.

### Storage and encryption

- Local directories and S3-compatible storage: AWS S3, Cloudflare R2, Backblaze B2, Wasabi, DigitalOcean Spaces and MinIO, with conditional-create detection and a fallback for storage without it.
- Content-defined deduplication, zstd compression and encryption of everything stored.
- Key slots: passphrases, a paper recovery code, and a write-only agent slot that can add backups but never read them; `pentym key` adds, removes and rotates them.
- A documented, versioned [repository format](docs/repository-format.md).

### Running it

- `pentym init` sets up the config, the minimal database roles and the encrypted repository; `pentym doctor` checks roles (including excess privilege), tools, TLS and storage.
- The agent: a scheduler with no overlapping runs, catch-up of missed runs, jitter and a dead-man's switch; locks, capture leases, failover between two agents and `pentym catch-up`.
- Retention with anchors and safety rules, `pin` and `unpin`, and a two-phase `pentym prune`.
- `pentym verify` at three levels (quick, standard, deep) and `pentym check`.
- Notifications: an HMAC-signed webhook, Slack and heartbeat pings, with deduplication and resolved messages.
- Observability: JSON logs, Prometheus metrics, the operations journal (`pentym history`) and `pentym debug bundle`.
- `pentym agent install` as a service on Linux, macOS and Windows; a multi-architecture container image; example Kubernetes manifests.
- A control socket for `pentym status --live`, `pentym agent reload` and `pentym backup --now`.
- Secret references `env:`, `file:`, `keychain:` and `cmd:`: secrets never on a command line or in a log.
- `--json` output and stable exit codes on every command.

### Distribution

- Binaries for Linux, macOS and Windows on amd64 and arm64, with checksums signed with Sigstore; the container image on ghcr.io; a Homebrew tap and a Scoop bucket; `go install`.

[Unreleased]: https://github.com/HakeemTheEmperor/pentymento/compare/v1.0.0...HEAD
[1.0.0]: https://github.com/HakeemTheEmperor/pentymento/releases/tag/v1.0.0
