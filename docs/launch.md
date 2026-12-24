# Undo the DROP: the design of Pentymento 1.0

<!-- Draft of the launch write-up (PRD 11.2). The narrated demo video (Brand 9.3) goes below the first section once it is recorded. -->

Someone runs `DROP TABLE orders` on a production Postgres. The usual way back is to restore last night's dump. That brings the table back, along with every other table as it was last night, and everything written since is gone, or has to be stitched back by hand. Point-in-time recovery tools do better: they replay the write-ahead log to a moment you choose. But you still have to find that moment, under pressure, and the result is a whole second cluster that you then copy the table out of.

Pentymento 1.0 is a single binary, `pentym`, for self-hosted Postgres 16 to 18 and MongoDB 7.0 to 9.0. It does those steps for you:

```sh
pentym events prod-pg
pentym restore prod-pg --before-event 3
```

The table comes back as it was just before the drop, under a safe name beside the live data, and the writes made since stay where they are. This write-up covers how that works, what it costs, and where it stops.

## What happens when you run that command

The agent, `pentym agent`, streams the log the database already writes: WAL from a physical replication slot on Postgres, and the oplog on a MongoDB replica set. It stores the log segment in progress every 10 seconds, so the recovery point is seconds, not zero. On Postgres it tells the server it may free WAL only after that WAL is stored. The slot therefore never lets go of anything that isn't safe.

While the log streams past, an event detector looks for destructive operations. On Postgres, the WAL holds no SQL, so pentym reads what a commit leaves behind. A commit record lists the relations whose statistics it drops, which are exactly the relations it drops, so that finds `DROP TABLE`. A table that keeps its oid while losing its storage file was truncated, or rewritten by `VACUUM FULL`, `CLUSTER` or `ALTER TABLE`. To tell those apart, pentym reads the catalog right after the commit, because a rewrite leaves a temporary table that the same commit drops. Only a real `TRUNCATE` is reported. The WAL names tables by number, so the agent keeps a catalog timeline: a copy of each database's catalog whenever it changed, to put a name on each event. On MongoDB, drops, `dropDatabase` and renames are ordinary oplog entries. Bulk deletes are bursts of at least 1,000 deletes on one collection, each within 10 seconds of the last. Collections that expire documents through a TTL index are left out.

Each event is stored with the exact log position a restore must stop before, and sent as an alert that names the command. `restore --before-event` then:

1. picks the newest snapshot whose log continues without a break up to that position;
2. brings it up in a **side instance**: a temporary server of the same version, from Docker or local binaries, listening on `127.0.0.1` only;
3. replays the stored log to just before the event;
4. copies what the event affected into production under a safe name (`orders_recovered_20261122`), in one transaction, with a restore role that can only create tables in one schema.

Production is never rolled back unless you ask for that with `--mode=rewind`. [Event detection](event-detection.md) and [Architecture](architecture.md) have the details.

## Restores read only the repository

Everything pentym knows lives in one **repository**, a local directory or an S3-compatible bucket, not in the agent. Snapshots, the log, events, checkpoints and the journal are all objects in it. So restores work whether or not an agent is running, from any machine that holds a full key slot. The agent can crash or be killed with `kill -9`; it resumes from its last checkpoint, and the log it had not yet stored is still on the server. If the log it needed is gone, because a slot was dropped or the oplog rolled over, it records a **gap**, says so, and takes a new base backup. `pentym status` shows the window you actually have, gaps included, rather than the one you configured.

Two agents can watch one target for failover, but only one captures it. The capturing agent holds a lease object, taken with the storage's conditional create and renewed every 30 seconds. Another agent takes over only after the lease has stood unchanged for two minutes. A holder that can't renew stops capturing after 90 seconds, well before anyone may start. The Kubernetes test in the release pipeline force-kills the lease holder and checks that the standby takes over.

## A database host that can't read its own backups

The agent runs where the database is, and that is the machine an attacker is most likely to reach. So the agent holds a write-only key slot. It encrypts each pack with a fresh data key, wraps that key to the repository's public key, and forgets it. Deduplication still works, because chunk IDs are keyed hashes the agent can compute and compare against the index without decrypting anything. Reading needs a full key slot, which stays off the host. With write-only storage credentials, or Object Lock, the host can't delete the history either.

Pentymento implements no cryptographic primitive. It uses XChaCha20-Poly1305, age (X25519), Argon2id and keyed BLAKE3 from established libraries, and a test fails the build if any other crypto package is imported. Secrets are always references (`env:`, `file:`, `keychain:`, `cmd:`), never values, and a test checks that none reaches a command line or a log. [Crypto design](crypto.md) has the constructions and the threat model, including what isn't hidden: object sizes, counts and timing.

## Backups you can prove

A backup that has never been restored is a hope. `pentym verify` restores snapshots into a side instance and checks that they boot, reach the recovery point they claim, and hold what was backed up: `quick`, `standard` and `deep` levels, on a schedule or from CI. A dead-man's switch alerts when backups stop. The [repository format](repository-format.md) is documented and versioned. A golden repository written by 1.0 is committed, and every pull request reads it, so later versions keep reading what 1.0 wrote.

## By the numbers, including where it loses

Measured on one i4i.2xlarge in us-east-1, one run each, against `pg_dump`/`mongodump` plus gzip, pgBackRest, WAL-G and Percona Backup for MongoDB. The [full results](../bench/results/2026-12-07-i4i.2xlarge/summary.md) have every tool, the raw data and the caveats.

- **Memory stays flat.** A backup peaked at 559 to 591 MiB on Postgres from 10 GB to 100 GB, and 593 to 621 MiB on MongoDB. That is flat, but higher than every other tool measured: pgBackRest stayed at 70 MiB.
- **Undoing a drop is slower, and keeps the later writes.** At 100 GB, pentym brought back a dropped table in 21m 42s; restoring the last dump took 14m 11s and lost every later write. WAL-G recovered the cluster to a readable copy in 2m 59s, before any copy back into production. On MongoDB at 100 GB, pentym took 1h 10m, against 31m 21s for the dump and 35m 39s for Percona Backup for MongoDB.
- **Storage is mixed.** Thirty daily snapshots of a 9.8 GB Postgres database took 45.5 GB, against 23.6 GB of gzipped dumps, and about 130 GB for pgBackRest and WAL-G with their WAL. On MongoDB, pentym was level with the others, at about 208 GB.
- **Overhead is moderate.** Capturing alone cost Postgres 9.6% of its pgbench throughput (p99 1.9 ms to 2.4 ms). A full-speed base backup on top cost 32%, or 15% when the backup was capped at 50 MB/s, as `pentym init` sets it up. On MongoDB, capturing cost nothing measurable.
- **Capture keeps up to a point.** On Postgres, lag stayed under a second at 2,000 transactions a second, and grew to 13 to 17 s at 8,000.

## What 1.0 does not do

- Point-in-time recovery needs the agent. One-shot `pentym backup` from cron or CI restores only to its snapshots.
- Postgres detection covers `DROP TABLE`, `TRUNCATE` and `DROP DATABASE`, not a mass `DELETE` or `UPDATE`. For those, restore to a time with `--at`.
- No MySQL, no sharded MongoDB, and no managed databases such as RDS, which don't allow physical WAL streaming. A standalone MongoDB server gets snapshots only, because it has no oplog.
- Restores need disk about the size of the database for the side instance.
- The binaries are signed with Sigstore, not by Apple or Microsoft.

## Getting it

```sh
brew install hakeemtheemperor/tap/pentym      # macOS and Linux
scoop install pentym                          # Windows, after adding the bucket
docker pull ghcr.io/hakeemtheemperor/pentymento:1
```

Then `sudo pentym init` asks a few questions, writes the config and creates the encrypted repository. The [quick start](tutorials/quick-start.md) takes about five minutes, and [Undo your first DROP](tutorials/undo-a-drop.md) walks through the restore. Every release is built and signed by the repository's own workflow; the [README](../README.md#verify-a-download) shows how to check a download.

## Why the name

In painting, a *pentimento* is a trace of an earlier version showing through: the artist changed their mind and painted over it, but the original is still there underneath. The word comes from the Italian *pentirsi*, to change one's mind. Databases get painted over all the time: rows are updated, tables are dropped, mistakes are made. Pentymento keeps every earlier layer recoverable, so when you change your mind, you can bring back exactly what was there.

*Pentimento* is a common word, shared with art history and a well-known memoir. The y makes the project distinct and searchable, and keeps the pronunciation: *pen-tih-MEN-toh*. The binary is `pentym`, *PEN-tim*.

Pentymento is Apache 2.0, at [github.com/HakeemTheEmperor/pentymento](https://github.com/HakeemTheEmperor/pentymento). Issues, questions and criticism are welcome there.
