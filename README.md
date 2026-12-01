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

## Quick start

```sh
go install github.com/HakeemTheEmperor/pentymento/cmd/pentym@latest
sudo pentym init                  # asks a few questions, writes the config, creates the encrypted repository
sudo pentym doctor                # checks roles, tools, TLS and storage
sudo pentym backup main-pg        # a first snapshot
sudo pentym agent install && sudo pentym agent start
sudo pentym status
```

`init` prints the minimal database roles to create (`pentym init --print-sql`, `--print-mongo`). The [quick start](docs/tutorials/quick-start.md) walks through it in five minutes, and [Undo your first DROP](docs/tutorials/undo-a-drop.md) shows the restore.

## By the numbers

<!-- bench:begin: written by `make bench-report` from bench/results; do not edit -->

Benchmarks are measured with `make bench` on documented hardware and published here, with their raw data in [bench/](bench/README.md), alongside v1.0. Until then this section has no figures.

<!-- bench:end -->

## How it works

One binary runs in two modes over one repository. One-shot commands (`backup`, `restore`, `verify`, `prune`, `status`) run from a terminal, cron or CI; `pentym agent` adds continuous capture, event detection and schedules. The repository, not the agent, is the source of truth: restores read only the repository, so they work whether or not an agent is running. [Architecture](docs/architecture.md) explains the rest.

## Why the name

In painting, a *pentimento* is a trace of an earlier version showing through — the artist changed their mind and painted over it, but the original is still there underneath. Databases get painted over all the time: rows are updated, tables are dropped, mistakes are made. Pentymento keeps every earlier layer recoverable, so when you change your mind, you can bring back exactly what was there.

## Documentation

[docs/](docs/README.md) has tutorials, the [operations guide](docs/how-to/README.md), the [command](docs/reference/commands.md) and [configuration](docs/reference/config.md) references, every [message](docs/errors/README.md) with its fix, and the [crypto design and threat model](docs/crypto.md).

## Status

Pentymento is working toward v1.0, which is not tagged yet: until then, commands and configuration may still change. Release binaries, Homebrew and Scoop packages and the container image come with v1.0.

## Contributing, security and licence

- [Contributing](CONTRIBUTING.md): building, testing and commit sign-off (DCO).
- [Security policy](SECURITY.md): report vulnerabilities to security@pentymento.dev, never in a public issue.
- Licensed under the [Apache License 2.0](LICENSE); see [NOTICE](NOTICE).
- Pentymento is a trademark of the project; forks use a different name. See [TRADEMARKS.md](TRADEMARKS.md).
