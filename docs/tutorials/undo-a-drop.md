# Undo your first DROP

You will drop a table on purpose, find the event Pentymento recorded, and bring the table back as it was just before the drop, while writes made afterwards stay untouched. Then the same for a MongoDB collection.

You need a target set up as in the [quick start](quick-start.md), with the agent running and at least one snapshot. The restore starts a **side instance**, a temporary server of your database's version, so you also need:

- [Docker](https://docs.docker.com/engine/install/) on the machine you restore from; or the server's binaries there, run by a user other than root (Postgres refuses to run as root);
- disk for the side instance, about the size of the database;
- a full key slot's passphrase: the agent's slot cannot read backups.

## Postgres

### 1. Make something to lose

```sh
sudo -u postgres psql -d app -c "CREATE TABLE orders AS SELECT i AS id, 'order ' || i AS note FROM generate_series(1, 1000) AS i"
sudo -u postgres psql -d app -c "CREATE TABLE audit (what text)"
```

Wait a few seconds, so the agent stores the WAL that holds them.

### 2. Make the mistake

```sh
sudo -u postgres psql -d app -c "DROP TABLE orders"
sudo -u postgres psql -d app -c "INSERT INTO audit VALUES ('written after the drop')"
```

The second write is the point: a whole-database restore would lose it. Pentymento will not.

### 3. Find the event

```sh
sudo pentym events main-pg --since 1h
```

The newest row is your `DROP TABLE public.orders in app`, with its number, `#1` on a new target, and the transaction it happened in. If you set up [notifications](../reference/config.md#notifications), the same event arrived as an alert with the command to run.

### 4. Restore to just before it

```sh
sudo pentym restore main-pg --before-event 1
```

Use the number `events` showed. pentym asks for a full slot's passphrase, then:

1. picks the newest snapshot before the drop whose WAL continues up to it;
2. restores it into a side instance and replays the WAL to just before the drop;
3. loads the dropped table into production as `public.orders_recovered_<date>`, with its indexes and constraints, in one transaction, as `pentym_restore`.

Production is not stopped, and nothing in it is overwritten.

### 5. Check, then put it back

```sh
sudo -u postgres psql -d app -c "SELECT count(*) FROM orders_recovered_$(date +%Y%m%d)"
sudo -u postgres psql -d app -c "SELECT * FROM audit"
```

1,000 rows are back, and the write made after the drop is still there. When you are satisfied, rename it into place:

```sh
sudo -u postgres psql -d app -c "ALTER TABLE orders_recovered_$(date +%Y%m%d) RENAME TO orders"
```

For a table that no longer exists, as here, `--in-place` loads it under its own name directly.

## MongoDB

The same flow, for a target `main-mg` on a replica set:

```sh
mongosh "<uri>" --eval 'db.getSiblingDB("shop").orders.insertMany([...Array(1000).keys()].map(i => ({_id: i})))'
mongosh "<uri>" --eval 'db.getSiblingDB("shop").orders.drop()'
sudo pentym events main-mg --since 1h
sudo pentym restore main-mg --before-event 1
mongosh "<uri>" --eval 'db.getSiblingDB("shop").getCollectionNames()'
```

`<uri>` is your connection string with a user that may write `shop`. The collection comes back as `shop.orders_recovered_<date>`, with its indexes.

## What else you can restore to

| You know | Use |
| --- | --- |
| The event | `--before-event <n>` |
| The time | `--at "2026-11-22 14:03"` (local time) or RFC 3339 |
| The Postgres transaction | `--xid <id>` |
| The Postgres WAL position | `--lsn 0/3A00F128` |

Name what to load with `--table` (Postgres) or `--collection db.name` (MongoDB), repeated for several. `--mode=rewind --data-dir <dir>` restores the whole cluster instead, which loses every change after the point; it is opt-in and asks you to type the target's name. [`pentym restore`](../reference/commands.md#pentym-restore-target) has every option.

## Limitations

- You can restore only to points inside the recovery window `pentym status` shows; a point in a gap is refused with the ranges that work.
- Foreign keys to tables that were not restored are left out, and printed with the statement that adds each back.
- A Postgres sequence continues up to 32 values past the last one used: Postgres logs sequences in batches.
- A MongoDB standalone server has no oplog: it can be restored only to its snapshots.
