# Architecture

Pentymento is one binary, `pentym`, that runs in two modes over one repository: one-shot commands, and the long-running agent. The repository, not the agent, is the source of truth for every backup and restore. This page explains how the parts fit; the [design document](design/pentymento-sdd.md) has the full detail.

## Restores read only the repository; the agent is optional

```mermaid
flowchart LR
    subgraph host["Database host, or a host that reaches it"]
        db[("Production database")]
        agent["pentym agent<br/>capture, events, schedules"]
    end
    subgraph anywhere["Any machine with a full key slot"]
        cli["pentym restore / verify"]
        side[("Side instance")]
    end
    repo[["Repository<br/>local directory or bucket"]]
    db -- "WAL or oplog,<br/>base backups" --> agent
    agent -- "write-only:<br/>encrypted packs, log segments,<br/>events, heartbeats" --> repo
    repo -- "snapshots and log" --> cli
    cli --> side
    side -- "extract the lost<br/>tables or collections" --> db
```

The agent writes to the repository with an agent key slot, which can write but never read; `pentym restore` reads the repository with a full key slot, rebuilds the database in a side instance, and copies back only what was lost. Source: [docs/diagrams/architecture.mmd](diagrams/architecture.mmd).

## Two modes, one core

All logic lives in one Go core; the CLI and the agent are thin callers of it.

| Mode | What runs | What you get |
| --- | --- | --- |
| One-shot commands | `pentym backup`, `restore`, `verify`, `prune`, `list`, `status`, `events`, `check`, `catch-up`, from a terminal, cron or CI | Snapshots on your schedule; every read and restore |
| `pentym agent` | A long-running process, usually installed as a service | Continuous capture of WAL or oplog, so you can restore to any moment; event detection; the built-in scheduler; alerts |

You can start with one-shot backups and add the agent later: both write the same repository, so nothing needs migrating. Point-in-time recovery needs the agent, because only it captures the log continuously.

The CLI never needs the agent. A local control socket serves only live status (`pentym status --live`), `pentym agent reload` and `pentym backup --now`; when nothing answers, commands read the repository instead and say so.

## The parts

| Part | Does |
| --- | --- |
| **Engines** (Postgres, MongoDB) | Take base backups (`BASE_BACKUP`, or `mongodump --archive`), capture the log (a physical replication slot, or a tailable cursor on the oplog), detect destructive events, restore into a side instance and extract objects back |
| **Chunker and packer** | Split every stream into content-defined chunks (FastCDC), so unchanged data is stored once; compress each chunk with zstd; encrypt it; group chunks into packs of about 16 MiB |
| **Index** | Records which pack holds each chunk, so a backup skips chunks already stored and a restore fetches only the chunks it needs |
| **Backends** | A local directory, or any S3-compatible bucket, behind one interface that needs only put, get, list, delete and a conditional create |
| **Instance providers** | Start a side instance of the snapshot's exact version, with Docker or local server binaries, on `127.0.0.1` with a random password |
| **Scheduler** | Runs each target's backup, verify, prune and check jobs on the lease holder, with no overlaps, jitter, and a dead-man's switch |
| **Notifier** | Sends alerts to Slack, signed webhooks and heartbeat monitors, through an outbox with retries |
| **Telemetry** | JSON logs, Prometheus metrics, the journal, `pentym history` and `pentym debug bundle` |

## How a backup flows

1. The engine streams a base backup: Postgres sends `base.tar` and friends over a replication connection; MongoDB's `mongodump --archive --oplog` writes to a pipe. Nothing goes to a temporary file.
2. Each stream is cut into chunks. A chunk whose keyed ID is already in the index is skipped: this is deduplication, and why a second snapshot of a quiet database costs little.
3. New chunks are compressed, encrypted with a fresh data key per pack, and uploaded in packs. The data key is wrapped to the repository's public key and then forgotten, so the agent cannot read what it wrote.
4. Only when every stream finished cleanly is the snapshot record committed. A failed backup leaves packs that a later prune collects, never a half snapshot.

Memory stays constant whatever the database's size: data flows through bounded buffers from the database to the repository.

## How continuous capture flows

While the agent holds a target's [lease](#who-captures), it stores the log as it arrives:

- **Postgres:** WAL from a physical replication slot. Each segment is stored as it fills, and the one in progress every 10 seconds. Only after a segment is stored does the agent tell Postgres it may free that WAL, so the slot never lets go of WAL that is not safe.
- **MongoDB:** oplog entries a majority of the replica set has written, in batches every 10 seconds.

After each stored piece the agent writes a checkpoint. A restarted agent resumes from it, after a crash or `kill -9`. If the log since the checkpoint is gone (a dropped slot, an oplog that rolled over), the agent records a gap, alerts, and takes a new base backup so recovery starts again after it. Gaps are never hidden: [`pentym status`](reference/commands.md#pentym-status) shows the window actually covered.

As the log streams past, the [event detector](event-detection.md) finds destructive operations and records them, so `pentym restore --before-event` knows exactly where to stop.

## How a restore flows

1. `pentym restore` picks the newest snapshot before the point whose log continues without a break up to it.
2. It restores that snapshot into a **side instance**, a temporary server of the same version on this machine, and replays the stored log to just before the point.
3. It **extracts** what you asked for, or what the event affected, into production under a safe name (`orders_recovered_20261122`), with the restore role, in one transaction.
4. Production keeps every write made since the mistake. Only with `--mode=rewind`, which you choose, is the whole cluster rolled back.

Restores need no agent and no access to the database host's files: only the repository, a full key slot, and disk for the side instance.

## Who captures

Several agents may watch one target, for failover, but exactly one captures it. Each target has a **lease** object in the repository, taken with a conditional create and renewed every 30 seconds. Another agent takes over only after the lease has stood unchanged for 2 minutes, or at once after a graceful stop. A holder that cannot renew for 90 seconds stops capturing, well before anyone else may start, so two agents never capture at once. Liveness is judged from the repository, never from the control socket.

Repository locks follow the same pattern: backups, verify and check take shared locks; prune's garbage collection and key rotation take the exclusive lock. On storage without conditional create, locks and leases fall back to a weaker protocol, and `pentym init` and `pentym doctor` say so.

## Security model

| Key | Held by | Used for |
| --- | --- | --- |
| Repository public key | Agents and CLI | Wrapping each pack's data key |
| Repository private key | Only full key slots | Unwrapping data keys to restore |
| Metadata key, chunk-ID key | Agents and admins | Encrypting the index, snapshots and journal; keyed chunk IDs |

An agent holds only an agent slot: it can write backups and logs, deduplicate against the index, and never read a backup. A compromised database host can therefore neither read the backup history nor, with write-only storage credentials or Object Lock, delete it. Secrets are always references (`env:`, `file:`, `keychain:`, `cmd:`), never values, and never appear on a command line or in a log. [Crypto design](crypto.md) has the constructions and the threat model.

## Where things run

| Part | Needs network access to | Runs on |
| --- | --- | --- |
| Agent | The database and the storage | The database host, or any machine that reaches the database |
| `pentym backup` | The database and the storage | As the agent, plus cron or CI |
| `pentym restore`, `verify` | The storage, and production for extraction | An admin machine, a restore host or a CI runner with disk about the size of the database |
| `list`, `status`, `events`, `history`, `check`, `prune` | The storage only | Anywhere |

[Deployment setups](how-to/deployment-setups.md) shows the three common layouts.

## Limitations

- Point-in-time recovery needs the agent running: one-shot backups alone restore only to their snapshots.
- A MongoDB standalone server has no oplog, so it gets snapshots only. Sharded MongoDB clusters are not supported in v1.
- Restores need disk about the size of the database for the side instance, and Docker or the database's own binaries of the backup's version.
- Managed Postgres services (RDS, Cloud SQL and the like) rarely allow physical WAL streaming, so managed databases get snapshots only; they usually have point-in-time recovery of their own.
- The recovery point is seconds, not zero: the WAL segment in progress is stored every 10 seconds, and oplog batches at least that often.
