# Event detection

While the agent (or `pentym catch-up`) captures a target, it watches the WAL or oplog for destructive operations and records each as an **event**: what happened, to which table or collection, and the exact position a restore must stop before. That is what makes `pentym restore --before-event 3` possible without you working out a timestamp under pressure. This page explains how events are found; [`pentym events`](reference/commands.md#pentym-events-target) lists them.

| Engine | Detected | Placed at |
| --- | --- | --- |
| Postgres 16, 17, 18 | `DROP TABLE`, `TRUNCATE`, `DROP DATABASE` | The commit's WAL position; a dropped database's drop record |
| MongoDB 7.0, 8.0, 9.0 (replica sets) | `drop`, `dropDatabase`, `renameCollection`, `bulk delete` | The first oplog entry of the operation |

Each event is recorded in the repository before the log holding it is stored, logged as a warning, counted in `pentym_events_detected_total`, and sent as a critical `destructive_event` alert naming the restore command.

## Postgres: reading commit records

The WAL holds no SQL: it records changes to files and catalog rows. pentym reads what the server writes when a transaction commits.

- **Drops.** A commit record lists the relations whose statistics the transaction drops, which are exactly the relations it drops. A table among them is a `DROP TABLE`; its TOAST table and indexes go with it and are not reported separately.
- **Truncates.** A table that keeps its oid while the commit removes its storage file was truncated, or rewritten (`VACUUM FULL`, `CLUSTER`, an `ALTER TABLE` that rewrites it) or moved (`ALTER TABLE ... SET TABLESPACE`). To tell them apart, pentym reads the catalog right after the commit: a rewrite swaps in a temporary table that the same commit drops, and a move changes the tablespace. Only a `TRUNCATE` is reported.
- **Database drops** are placed at the drop record, not the commit: the database's files are gone from that record on.
- **Never reported:** `REINDEX`, views, temporary tables and system catalogs.

### The catalog timeline

The WAL names tables by number (their relfilenode and oid), not by name. To name them, the agent keeps a **catalog timeline**: it reads the catalog of every database that allows connections every 30 seconds, at each base backup, and right after a commit that may be a `TRUNCATE`, and stores a copy in the repository whenever it changed. An event is named from the newest copy taken before it.

The backup role reads the catalog, so it needs `CONNECT` on each database, which `PUBLIC` has by default. A database it cannot connect to is still listed, and its tables' events are reported unnamed.

## MongoDB: reading oplog entries

Destructive operations are ordinary oplog entries, also inside `applyOps` (transactions and batched deletes):

| Event | Found from |
| --- | --- |
| `drop` | A `drop` command; also the collection a `renameCollection` with `dropTarget` replaced |
| `dropDatabase` | A `dropDatabase` command. MongoDB first drops each collection; those drops are folded into one event, placed at the first of them |
| `renameCollection` | A `renameCollection` command |
| `bulk delete` | 1,000 deletes on one collection, each within 10 seconds of the one before; one event per burst, placed at its first delete |

A collection drop is held back until something else happens in its database, or its batch is stored, so that a following `dropDatabase` can claim it. A rename between databases is reported as a `drop` of the source, because MongoDB copies the collection and then drops it.

**Not reported:** the `local` and `config` databases, system collections, the temporary collections `$out` and `mapReduce` write, and delete bursts on a collection that expires documents itself (a TTL index, or a time-series collection with `expireAfterSeconds`). The agent checks for those when a burst reaches 1,000; if the check fails, the burst is reported.

## From an event to a restore

```sh
pentym events prod-pg --since 2h
pentym restore prod-pg --before-event 3
```

`--before-event` stops replay just before the event's position and, unless you name objects yourself, loads what the event affected: the table of a `DROP TABLE` or `TRUNCATE`, or the collection of a `drop`, `renameCollection` or `bulk delete`. [Undo your first DROP](tutorials/undo-a-drop.md) walks through it.

## Limitations

- Events are found only in log that is captured, by the agent or by `pentym catch-up`: nothing written before capture first started, and nothing in a gap.
- Postgres: only `DROP TABLE`, `TRUNCATE` and `DROP DATABASE`. A mass `DELETE` or `UPDATE` is not detected in v1; restore to a time with `--at` instead.
- Postgres: a table created and dropped between two catalog reads is reported as an unknown table with its oid.
- Postgres: events in a database other than the target's `database` are found and listed, but `--before-event` loads tables only into the target's `database`; name the tables, or rewind.
- MongoDB: a delete burst split by an agent restart is counted afresh in each part, and reported only if one part reaches 1,000. A user's own mass delete on a collection with a TTL index is not reported.
- MongoDB: a standalone server has no oplog, so nothing is detected.
- Detection tells you what happened and where; it does not stop the operation.
