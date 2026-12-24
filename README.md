<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/web/banner-dark.svg">
  <img src="docs/brand/web/banner.svg" width="100%" alt="Pentymento: Undo the DROP.">
</picture>

# Pentymento™

**Undo the DROP.** Point-in-time recovery and undo-DROP for self-hosted Postgres and MongoDB, in a single binary.

Pentymento is pronounced *pen-tih-MEN-toh*; its binary, `pentym`, is *PEN-tim*.

Someone runs `DROP TABLE orders` in production. Pentymento has already captured every change up to that moment, recorded the drop as an event, and sent you the command that undoes it:

```sh
pentym events prod-pg
pentym restore prod-pg --before-event 3
```

The table comes back as it was just before the drop, beside the live database, and every write made since stays where it is.

<!-- Demo GIF slot: the two-act demo (Build Order C35) goes here, with a transcript of its commands. -->

## Why Pentymento

- **Undo the mistake.** The agent streams WAL from a replication slot, or tails the MongoDB oplog, so you can restore to seconds before a mistake. It detects `DROP TABLE`, `TRUNCATE` and `DROP DATABASE` on Postgres, and `drop`, `dropDatabase`, `renameCollection` and bulk deletes on MongoDB, and restores just what was lost into production under a safe name.
- **Backups you can prove.** `pentym verify` restores snapshots into a side instance and checks they boot, reach the recovery point they claim, and hold what was backed up. `pentym status` shows the recovery window you actually have, gaps included, and a dead-man's switch catches backups that stopped.
- **Secure by design.** Agents hold a write-only key: a compromised database host can neither read the backup history nor, with write-only storage credentials or Object Lock, delete it. Everything is encrypted, and secrets are references, never on a command line or in a log. `pentym doctor` flags roles with too much privilege.
- **One binary, no babysitting.** One `pentym` for Linux, macOS and Windows, with a built-in scheduler, alerts to Slack and webhooks, and a service installer. Memory stays constant whatever the database's size, and content-defined deduplication keeps repeated snapshots small. It still needs a database role, a storage location and a key, and `pentym init` sets those up with you.

| Engine | Snapshots | Point-in-time recovery | Events |
| --- | --- | --- | --- |
| Postgres 16, 17, 18 | Native `BASE_BACKUP` | WAL from a physical replication slot | `DROP TABLE`, `TRUNCATE`, `DROP DATABASE` |
| MongoDB 7.0, 8.0, 9.0, replica sets | `mongodump --oplog` | Oplog tailing | `drop`, `dropDatabase`, `renameCollection`, bulk delete |
| MongoDB standalone | `mongodump` | — (no oplog) | — |

Backups go to a local directory or any S3-compatible bucket: AWS S3, Cloudflare R2, Backblaze B2, Wasabi or MinIO.

## Install

| Where | Command |
| --- | --- |
| macOS and Linux, with Homebrew | `brew install hakeemtheemperor/tap/pentym` |
| Windows, with Scoop | `scoop bucket add hakeemtheemperor https://github.com/HakeemTheEmperor/scoop-bucket` then `scoop install pentym` |
| Containers | `docker pull ghcr.io/hakeemtheemperor/pentymento:1` |
| With Go 1.26 or later | `go install github.com/HakeemTheEmperor/pentymento/cmd/pentym@latest` |
| By hand | An archive for Linux, macOS or Windows, on amd64 or arm64, from the [latest release](https://github.com/HakeemTheEmperor/pentymento/releases/latest) |

`pentym --version` prints the version and the commit it was built from. MongoDB snapshots also need `mongodump`, and restores and verification start a side instance of the backup's version, from Docker or the database's own server binaries; `pentym doctor` says what is missing.

### Verify a download

Every release is built and signed by this repository's release workflow, with no key to leak (Sigstore keyless). For a downloaded archive of `v1.0.0`:

```sh
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/HakeemTheEmperor/pentymento/.github/workflows/release.yml@refs/tags/v1.0.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

or, with the GitHub CLI, `gh attestation verify pentym_1.0.0_linux_amd64.tar.gz --repo HakeemTheEmperor/pentymento`. The image is signed the same way; [Verify a release](docs/releasing.md#verify-a-release) has its commands. The binaries are not signed by Apple or Microsoft: the Homebrew cask lets macOS run `pentym`, but a binary downloaded by hand needs `xattr -d com.apple.quarantine pentym`, and Windows SmartScreen may warn about `pentym.exe`.

## Quick start

```sh
sudo pentym init                  # asks a few questions, writes the config, creates the encrypted repository
sudo pentym doctor                # checks roles, tools, TLS and storage
sudo pentym backup main-pg        # a first snapshot
sudo pentym agent install && sudo pentym agent start
sudo pentym status
```

`init` prints the minimal database roles to create (`pentym init --print-sql`, `--print-mongo`). The [quick start](docs/tutorials/quick-start.md) walks through it in five minutes, and [Undo your first DROP](docs/tutorials/undo-a-drop.md) shows the restore.

## By the numbers

<!-- bench:begin: written by `make bench-report` from bench/results; do not edit -->

| Metric | Postgres | MongoDB |
| --- | --- | --- |
| Peak memory of a pentym backup | 559 MiB at 10 GB, 591 MiB at 50 GB, 570 MiB at 100 GB | 596 MiB at 10 GB, 593 MiB at 50 GB, 621 MiB at 100 GB |
| Storage after daily backups | 45.5 GB for 30 daily snapshots of 9.8 GB, against 23.6 GB of gzipped dumps | 207.7 GB for 30 daily snapshots of 10.5 GB, against 212.7 GB of gzipped dumps |
| Time to undo a drop | 21m 42s at 100 GB, later writes kept; restoring the last dump: 14m 11s, later writes lost | 1h 10m at 100 GB, later writes kept; restoring the last dump: 31m 21s, later writes lost |
| Database overhead | agent off: p99 1.9 ms; capturing: -9.6% throughput, p99 2.4 ms; capturing + backup at 50MB/s: -15.0% throughput, p99 3.4 ms; capturing + backup: -32.1% throughput, p99 4.4 ms | agent off: p99 6.1 ms; capturing: -0.0% throughput, p99 6.2 ms; capturing + backup at 50MB/s: -18.0% throughput, p99 8.9 ms; capturing + backup: -19.0% throughput, p99 8.9 ms |
| Capture lag | 500/s: p50 1.1 s, p99 2.3 s; 2000/s: p50 0.4 s, p99 0.8 s; 8000/s: p50 13 s, p99 17 s | 500/s: p50 5.0 s, p99 11 s; 2000/s: p50 3.0 s, p99 8.0 s; 8000/s: p50 2.0 s, p99 8.0 s |

One run on i4i.2xlarge in us-east-1 (Intel(R) Xeon(R) Platinum 8375C CPU @ 2.90GHz, 8 vCPU, 66.3 GB), 2026-12-04. Every tool, the reference tools included, with ranges and raw data: [bench/results/2026-12-07-i4i.2xlarge/summary.md](bench/results/2026-12-07-i4i.2xlarge/summary.md).

<!-- bench:end -->

## How it works

One binary runs in two modes over one repository. One-shot commands (`backup`, `restore`, `verify`, `prune`, `status`) run from a terminal, cron or CI; `pentym agent` adds continuous capture, event detection and schedules. The repository, not the agent, is the source of truth: restores read only the repository, so they work whether or not an agent is running. [Architecture](docs/architecture.md) explains the rest.

## Why the name

In painting, a *pentimento* is a trace of an earlier version showing through — the artist changed their mind and painted over it, but the original is still there underneath. Databases get painted over all the time: rows are updated, tables are dropped, mistakes are made. Pentymento keeps every earlier layer recoverable, so when you change your mind, you can bring back exactly what was there.

## Documentation

[docs/](docs/README.md) has tutorials, the [operations guide](docs/how-to/README.md), the [command](docs/reference/commands.md) and [configuration](docs/reference/config.md) references, every [message](docs/errors/README.md) with its fix, and the [crypto design and threat model](docs/crypto.md).

## Status

Pentymento 1.0 is the first stable release. From 1.0 on, commands, flags, configuration keys, exit codes, `--json` output and the repository format change incompatibly only in a new major version, and every later 1.x release reads the repositories 1.0 writes: a golden repository written by 1.0 checks it on every pull request. What changed in each version is in the [changelog](CHANGELOG.md).

## Contributing, security and licence

- [Contributing](CONTRIBUTING.md): building, testing and commit sign-off (DCO).
- [Security policy](SECURITY.md): report vulnerabilities to security@pentymento.dev, never in a public issue.
- Licensed under the [Apache License 2.0](LICENSE); see [NOTICE](NOTICE).
- Pentymento is a trademark of the project; forks use a different name. See [TRADEMARKS.md](TRADEMARKS.md).
