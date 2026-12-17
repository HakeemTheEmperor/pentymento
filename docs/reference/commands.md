# Commands

Every command has `--help` with examples, prints its result on stdout (as JSON with `--json`), and exits with a stable [exit code](exit-codes.md). Defaults are listed together in [Defaults](defaults.md).

| Command | Does | Key slot |
| --- | --- | --- |
| [`pentym init`](#pentym-init) | Create an encrypted repository; print the minimal roles | creates them |
| [`pentym key`](#pentym-key) `add`, `list`, `remove`, `export`, `rotate` | Manage key slots | full (`list`: none) |
| [`pentym doctor`](#pentym-doctor-target) | Check tools, versions, privileges, TLS and storage | none |
| [`pentym backup`](#pentym-backup-target) | Take a snapshot now | any |
| [`pentym list`](#pentym-list) | List snapshots | any |
| [`pentym status`](#pentym-status) | Show recovery windows, agents and the last verify | any |
| [`pentym events`](#pentym-events-target) | List detected destructive events | any |
| [`pentym restore`](#pentym-restore-target) | Restore to a point and load what was lost | full |
| [`pentym verify`](#pentym-verify-target) | Prove a snapshot restores | full |
| [`pentym check`](#pentym-check-target) | Check repository integrity | full |
| [`pentym prune`](#pentym-prune) | Apply the retention policy | full |
| [`pentym pin`](#pentym-pin-snapshot), [`unpin`](#pentym-unpin-snapshot) | Keep a snapshot, or let retention decide again | any |
| [`pentym dump`](#pentym-dump-snapshot) | Export a snapshot as a plain file | full |
| [`pentym catch-up`](#pentym-catch-up-target) | Store the log retained while no agent captured | any |
| [`pentym history`](#pentym-history-target) | Show the operations journal | any |
| [`pentym agent`](#pentym-agent) | Run continuous capture and the scheduler | agent |
| [`pentym agent install`](#pentym-agent-install), [`uninstall`, `start`, `stop`](#pentym-agent-uninstall-start-stop) | Manage the agent's service | none |
| [`pentym agent reload`](#pentym-agent-reload) | Reload the running agent's config | none |
| [`pentym repo`](#pentym-repo) `rebuild-index`, `upgrade` | Maintain the repository | any, full |
| [`pentym notify test`](#pentym-notify-test) | Send a sample alert | none |
| [`pentym debug bundle`](#pentym-debug-bundle) | Collect a redacted support archive | none |

## Global flags

Every command takes these:

| Flag | Meaning |
| --- | --- |
| `--config <file>` | The config file; default `$PENTYM_CONFIG`, else `/etc/pentym/config.yaml` (Linux), `/usr/local/etc/pentym/config.yaml` (macOS) or `%ProgramData%\pentym\config.yaml` (Windows). See [Configuration](config.md#where-the-file-is) |
| `--json` | Print the result as JSON on stdout, and a failure as an error document ([exit codes](exit-codes.md)) |
| `-q`, `--quiet` | Print only results and errors |
| `-v`, `--verbose` | Print more detail, such as message IDs |
| `--color auto\|always\|never` | Colour output; default `auto`: colour on a terminal, but not with `NO_COLOR` set, in CI (`CI` set) or with `TERM=dumb` |
| `--ascii` | ASCII instead of Unicode symbols: `OK`, `WARN`, `FAIL`, `->` and `...` for `✓`, `!`, `✗`, `→` and `…` |
| `--log-format text\|json` | The log format; default text in a terminal, JSON otherwise ([Logs](logging.md)) |
| `--debug` | Print the structured debug log to stderr |
| `--version` | Print the version and exit |

Secrets never go on the command line. Flags that take a passphrase take a [secret reference](config.md#secrets) such as `env:NAME` or `file:/path`, and refuse a plain value. In a terminal, pentym asks for passphrases instead, without echoing them.

## `pentym init`

Creates an encrypted repository at `repository.path` or in the bucket of `repository.s3` (see [Configuration](config.md#repository)) with:

- at least two **full key slots**, or one full slot and a **paper recovery code**: losing the only way to unlock would make every backup unreadable;
- an **agent slot**, which can write backups but never read them.

```sh
pentym init
pentym init --key env:PENTYM_KEY --key file:/root/second-key --agent-key env:PENTYM_AGENT_KEY
pentym init --key env:PENTYM_KEY --paper --agent-key env:PENTYM_AGENT_KEY
```

| Flag | Meaning |
| --- | --- |
| `--key <reference>` | Add a full passphrase slot; repeatable |
| `--age-recipient <age1…>` | Add a full slot unlocked by that age identity; repeatable |
| `--paper` | Add a full slot unlocked by a paper recovery code, printed once |
| `--agent-key <reference>` | The agent slot's passphrase |
| `--insecure-test-mode` | Create an unencrypted repository for local development; no slots |

In a terminal, `init` asks for whatever the flags leave out: the first passphrase, then a second one (leave it empty to get a paper recovery code instead), then the agent slot's passphrase. Each new passphrase is typed twice.

`init` refuses:

- fewer than two full slots counting the paper code ([PTM-4005](../errors/PTM-4005.md));
- two full slots with the same passphrase;
- an agent passphrase equal to a full slot's, because a database host holding it could then unlock everything;
- a location that already holds a repository ([PTM-3003](../errors/PTM-3003.md)).

It also tests that the storage honours conditional create, by creating the same object twice, records the result in the repository, and warns if it does not ([PTM-3005](../errors/PTM-3005.md)). `--insecure-test-mode` works only with a local path.

The paper recovery code is printed on stdout once and stored nowhere: write it down and keep it offline. It is never logged or journaled.

### Setting up from nothing

When the config file does not exist yet, `init` in a terminal asks a few questions, writes a config for the answers (readable only by its owner) and then creates the repository. It never replaces an existing config.

| Question | Decides |
| --- | --- |
| Where does pentym run? | The setup (PRD 4.3): on the database host, on a separate backup host, or in Kubernetes |
| Where should backups be kept? | `repository.path`, or `repository.s3` for `s3://bucket/prefix` (with the region and an optional endpoint; credentials come from the AWS default chain) |
| Which database, its name, how to reach it | One target, with the minimal roles `pentym_backup`, `pentym_repl` and `pentym_restore` as its credentials |
| How much recent data could you afford to lose? | The mode: seconds to minutes runs the agent, with `schedule.backup: daily 02:00`; up to a day is a daily backup from cron, with no agent |
| Save the agent slot's passphrase? | `repository.key: file:<config dir>/agent.key`, holding the agent slot's passphrase, readable only by its owner |

What the config gets for each setup:

| Setup | Connection | Passwords | Also |
| --- | --- | --- | --- |
| Same host | Postgres: the Unix socket with peer authentication. MongoDB: the default socket or `localhost` | None for Postgres; MongoDB `file:` references under `<config dir>/secrets/` | `max_rate: 50MB/s`, so base backups leave the database disk bandwidth |
| Separate host | Postgres: `sslmode: verify-full`, with the CA you give. MongoDB: `tls=true` | `file:` references under `<config dir>/secrets/` | The access rules for the backup host's address |
| Kubernetes | As a separate host | `env:` references, `repository.key: env:PENTYM_AGENT_KEY` | Use with [`deploy/kubernetes`](../../deploy/README.md#kubernetes) |

Every config gets init's retention: `pitr_window: 7d`, `keep_last: 3`, `keep_daily: 7`, `keep_weekly: 4`, `keep_monthly: 6`.

### Advice

After creating the repository, `init` prints advice for the setup: in a terminal it asks the two setup questions when the wizard did not, and elsewhere `--setup` and `--data-loss` give the answers (`--json` puts it under `setup`). For each target:

- **The storage estimate:** about 1.3 times the database's size under init's retention, plus the PITR window of WAL or oplog with the agent. `init` connects as the backup role to measure the database; when it cannot, it says why and gives the formula.
- **The access rules** for the database server: for Postgres on the same host, `pg_hba.conf` lines with peer authentication and the `pg_ident.conf` map for the system users that run pentym; on a separate host, `hostssl` lines for the backup host's address (`--allow-from`, or the address this host reaches the server from), or for MongoDB the `net.tls` settings.
- **Notes**: `max_rate` on the same host, TLS on another host, and the backup schedule the agent needs. A MongoDB standalone server has no oplog, so it is told a daily backup is all it can have.

Then the commands that create the roles, and the next steps: `pentym doctor`, `pentym agent install` and `start` (or the crontab line, or `schtasks` on Windows), a first `pentym backup`, and running `prune` and `verify` where a full key slot unlocks.

### Minimal roles

`--print-sql` and `--print-mongo` print the roles pentym needs and no more (PRD 8.3), with no config and no repository:

```sh
pentym init --print-sql --database app > pentym-roles.sql
psql -d app -v ON_ERROR_STOP=1 -f pentym-roles.sql
pentym init --print-mongo > pentym-users.js     # then load("pentym-users.js") in mongosh
```

| Role | Postgres | MongoDB |
| --- | --- | --- |
| `pentym_backup` | `LOGIN REPLICATION`, member of `pg_read_all_settings` and `pg_read_all_stats`; not a superuser | `backup` and `read` on `local`; base backups and oplog capture |
| `pentym_repl` | `LOGIN REPLICATION`, for WAL capture | — |
| `pentym_restore` | `LOGIN`, `CONNECT` on `--database` (default `postgres`), `USAGE, CREATE` on `--schema` (default `public`) | `restore` |

Passwords are never written: the SQL ends with psql's `\password` for each role, and the mongosh script calls `passwordPrompt()`. `--setup same-host` makes the Postgres roles password-free, for peer authentication. With `--setup separate-host --allow-from <address>`, the access rules are added as comments, and the MongoDB backup user may log in only from that address (`authenticationRestrictions`).

| Flag | Meaning |
| --- | --- |
| `--print-sql`, `--print-mongo` | Print the minimal roles, then exit |
| `--database`, `--schema` | With `--print-sql`: where restores load tables |
| `--setup` | `same-host`, `separate-host` or `kubernetes` |
| `--data-loss` | `minutes` (the agent) or `day` (a daily cron backup) |
| `--allow-from <address>` | The address or network pentym connects from, for a separate host's access rules |

## `pentym key`

Manages key slots: the ways to unlock the repository. Every slot opens the same keys; removing a slot stops that way of unlocking.

| Command | Unlocks with | Does |
| --- | --- | --- |
| `pentym key list` | nothing | Lists the slots; warns when only one full slot is left |
| `pentym key add` | a full slot | Adds a passphrase slot, or an age slot with `--age-recipient` |
| `pentym key remove <slot>` | a full slot | Removes a slot; the last full slot cannot be removed ([PTM-4002](../errors/PTM-4002.md)) |
| `pentym key export --paper` | a full slot | Adds a paper slot and prints its recovery code once |
| `pentym key rotate` | a full slot | Generates a new key pair and re-wraps every data key to it (see below) |

`key add` flags:

| Flag | Meaning |
| --- | --- |
| `--key <reference>` | The new slot's passphrase; in a terminal it is asked for instead |
| `--age-recipient <age1…>` | Make an age slot for that identity instead of a passphrase slot |
| `--agent` | Make an agent slot, which can write backups but never read them |
| `--label <name>` | A name shown in `key list` |

The commands that unlock read the passphrase, recovery code or age identity from the terminal, or from `repository.key` when there is no terminal. `--slot <id>` tries only that slot, which saves one Argon2id derivation per other slot.

Every change is journaled with the secret reference used, never the secret.

### `pentym key rotate`

Generates a new repository key pair, re-wraps every data key in the index and every log segment's key to it, and keeps the replaced private key, encrypted, as `keys/private-<n>`. Packs are never rewritten, and slots are unchanged. It holds the exclusive lock and is journaled; if it is interrupted, everything stays readable and running it again finishes the work.

Rotation protects data written after it. Whoever holds a replaced private key can still read data written before: see [Key rotation](../crypto.md#key-rotation).

## `pentym check [target]`

Checks the repository's integrity (verify level L0):

| Step | Checks |
| --- | --- |
| slots | Every key slot parses; warns with one full slot ([PTM-4006](../errors/PTM-4006.md)); every replaced private key opens |
| index | Every index file matches its name and decrypts |
| packs | Every pack the index lists exists and is long enough; warns about unindexed packs and stray objects |
| snapshots | Every snapshot decrypts, its chunk lists read back, and every chunk it references is indexed |
| data | A sample of packs is downloaded whole: its hash matches its name, its trailer matches the index, and every chunk decrypts and matches its ID |
| segments | A sample of log segments is downloaded and decrypted |

| Flag | Meaning |
| --- | --- |
| `--sample <percent>` | The share of packs and log segments read in full; default 5, at least one of each |
| `--full` | Read every pack and log segment |
| `--slot <id>` | Unlock with this slot only |

With a target, only that target's snapshots, the packs they use and its log segments are checked.

`check` needs a full key slot, holds a shared lock so prune cannot delete what it reads, and is journaled. It prints a table with one row per step and a message per problem ([PTM-7001](../errors/PTM-7001.md) to [PTM-7004](../errors/PTM-7004.md)); `--json` prints the whole report. It exits with code 7 when it finds an error; warnings alone exit 0.

## `pentym repo`

| Command | Unlocks with | Does |
| --- | --- | --- |
| `pentym repo rebuild-index` | any slot | Rebuilds the index from the pack trailers and replaces the old index files |
| `pentym repo upgrade` | a full slot | Upgrades the repository to the newest format this pentym understands |

Both hold the exclusive lock and are journaled, and both take `--slot <id>`.

`rebuild-index` writes the new index files before deleting the old ones, so an interrupted rebuild loses nothing. Packs whose trailer cannot be read are listed, and the command exits with code 7 ([PTM-7002](../errors/PTM-7002.md)).

`upgrade` is the only thing that changes the repository format: upgrading pentym never does. Run it only after every pentym that uses the repository (agents, CLIs, CI jobs) is upgraded, because older versions refuse a newer format ([PTM-3001](../errors/PTM-3001.md)). In a terminal it lists the steps and asks for confirmation (default No; declining exits with code 9). Format 1 is the only format so far, so it reports that the repository is current.

## `pentym doctor [target]`

Checks what pentym needs on this machine and for each target, and prints one row per check:

| Check | Reports |
| --- | --- |
| `<engine> server` | Each directory in `tools.<engine>` or on PATH holding the server binary (`postgres`, `mongod`), with its version |
| `<engine> tools` | The client tools (`pg_dump`, `pg_restore`, `pg_basebackup`, `initdb`, `pg_ctl`; `mongodump`, `mongorestore`) and their versions |
| `docker` | Whether the Docker daemon is reachable, and its version |
| `instance providers` | The `instance_provider` order and what each can start |
| `repository` | The repository's storage (a local directory or an S3 bucket), its capabilities, and a conditional-create test compared with what `init` recorded |
| `canary <target>` | Whether the target's canary is on, how often the agent updates it and as whom. doctor does not write to production |
| `bucket object lock` | For an S3 bucket: its default Object Lock retention, and a warning when it outlasts `retention.pitr_window`, so what prune deletes stays stored until the lock ends ([PTM-3008](../errors/PTM-3008.md)) |
| `bucket lifecycle rules` | For an S3 bucket: a warning for each enabled lifecycle rule that expires repository objects or moves them to another storage class ([PTM-3009](../errors/PTM-3009.md)) |
| `repository filesystem` | For a local repository: its filesystem, and a warning on a network filesystem (NFS, SMB, 9P, a network drive) or one pentym cannot classify (FUSE), where exclusive create and rename may not be atomic, so locks and capture leases may not hold |
| `secrets` | A warning listing each secret written in the config in plaintext (allowed only with `allow_plaintext_secrets`) |
| `backup role <target>` | Connects as `credentials.backup` and checks what base backups need: the server version, `REPLICATION` (Postgres) or `backup` and `read` on `local` (MongoDB), `wal_level`, a free WAL sender, a replication connection. Too much privilege is a warning ([PTM-2004](../errors/PTM-2004.md), [PTM-2010](../errors/PTM-2010.md)) |
| `replication role <target>` | When `credentials.replication` is set: `REPLICATION` (Postgres) or reading the oplog (MongoDB), and nothing more |
| `restore role <target>` | When `credentials.restore` is set: creating tables in a schema of the target's database ([PTM-2013](../errors/PTM-2013.md)) or the `restore` role, and nothing more. When unset, says what restores cannot do |
| `tls <target>` | A Unix socket or loopback needs no TLS. A server on another host fails without TLS required (`sslmode` `disable`, `allow` or `prefer`; a MongoDB `uri` without `tls=true`), and warns when the certificate is not verified (`sslmode: require`, `tlsInsecure`) |
| `versions <target>` | The server's version against `pg_dump` and `pg_restore` here, which must be at least its major version (older ones fail), and whether Docker or local binaries can start a side instance of that version |

With a target, only that target and its engine are checked; otherwise every target and the engines they use, or both engines when none is configured. Missing tools are failures when targets are configured, warnings otherwise. Each target's checks are given 30 seconds. `doctor` exits with code 1 when a check fails; warnings alone exit 0.

## `pentym backup <target>`

Takes a base backup of a target and commits it as a snapshot (SDD 6.1):

1. Checks the connection and the backup role's privileges, as `doctor` does; a failure stops the backup, warnings are printed.
2. Takes a shared repository lock, so prune's garbage collection cannot run at the same time.
3. Records the target's inventory, then streams the backup straight into the repository: chunked, deduplicated, compressed, encrypted and packed. Nothing is written to temporary files, and memory stays constant whatever the database's size.
4. Commits the snapshot only if the backup finished cleanly. A failed or cancelled backup commits nothing; the packs it uploaded are removed by a later prune.
5. Journals the outcome.

For Postgres, the backup uses `BASE_BACKUP` over a replication connection, falling back to `pg_basebackup` for clusters without tablespaces. It includes the WAL the snapshot needs to restore on its own, and a temporary replication slot keeps the server from removing that WAL during the backup. Each archive (`base.tar`, one per tablespace, and the backup manifest) is stored as its own stream.

For MongoDB, the backup runs `mongodump --archive` from the [Database Tools](../tools.md#mongodb-snapshots-with-mongodump) and stores the archive as one stream, `mongodump.archive`. On a replica set it adds `--oplog`, so the snapshot restores to one consistent point, and records the first and last oplog timestamps it holds as its log positions. A standalone server has no oplog: its snapshots are taken without one, record no positions, and allow no point-in-time recovery, which the backup reports as a warning ([PTM-2011](../errors/PTM-2011.md)). Sharded clusters are refused.

It unlocks the repository with any key slot; an agent slot is enough. It prints the snapshot ID on stdout, and with `--json` the snapshot and what the backup stored. With `--now` the running agent takes the backup instead, through its control socket, with its own connection, key slot and lock; the result is printed the same way. If no agent answers, it says so with the last heartbeat in the repository and exits with code 5; run it without `--now` to take the backup here.

## `pentym list`

Lists the snapshots, oldest first: ID, target, engine and version, start time, duration, size of all its streams, and whether it is pinned (with the reason). `--json` adds the log positions, the timeline, the streams and the backup method. It unlocks the repository with any key slot. Log coverage is added with continuous capture.

## `pentym prune`

Applies the [retention policy](config.md#retention) to every target in the repository, in two phases (SDD 6.6):

1. **Forget**, without any lock, so capture never waits: deletes the records of snapshots no rule keeps, each target's log segments that end before its anchor's start (and partial WAL segments a later upload replaced), old metadata, events past `retention.events`, and journal months past `retention.journal`, each summarised first under `journal-summary/`.
2. **Collect garbage**, under the exclusive lock: marks every pack a remaining snapshot uses, through its chunk lists, then deletes the packs nothing uses. A pack stored within the safety margin, the larger of 24 hours and twice the longest backup run, is never deleted. Index files are rewritten without those packs before any is deleted, so a crash at any point leaves only leftovers for the next prune. Packs still partly used are kept whole.

It first prints what it will delete: per target, the snapshots kept and forgotten and the anchor, then the log segments, metadata and journal months, and the packs garbage collection would free; `-v` lists each forgotten snapshot. In a terminal it then asks `delete these? [y/N]`; `--yes` skips the question; without a terminal, as from cron, it goes ahead. `--dry-run` stops after the plan. `--json` prints the plan, each snapshot with `keep` and its `reasons` (`last`, `daily`, `weekly`, `monthly`, `yearly`, `within`, `pinned`, `anchor`, `newest`, `newest verified`, `backups failing`), and what was collected.

- It needs a full key slot, since garbage collection reads every snapshot's chunk lists, and storage credentials that can delete.
- If a target's last 3 backups failed, it keeps all that target's snapshots and says so ([PTM-3006](../errors/PTM-3006.md)).
- While a backup holds its shared lock, the first phase still runs, garbage collection reports the lock ([PTM-3004](../errors/PTM-3004.md)) and the command exits with code 1; the next prune collects the garbage. It also removes lock records left by crashed processes (not refreshed for 30 minutes) and, on local storage, the temporary files of writes a crash interrupted, once they are older than the safety margin.
- If a snapshot references a chunk the index does not list, garbage collection deletes nothing ([PTM-3007](../errors/PTM-3007.md)).
- It is journaled as `prune`, with what it deleted and the bytes freed.

## `pentym notify test`

Sends a sample alert to one configured channel now, through the same code as real alerts, and says whether it arrived: `--channel <name>` (required) and `--severity info|warning|critical` (default `warning`). A heartbeat channel gets a ping. It exits with code 1 when delivery fails ([PTM-9001](../errors/PTM-9001.md)), with the cause; `--json` prints `{"channel", "severity", "delivered", "error"}`. The attempt is journaled when the repository unlocks without a prompt. See [Notifications](config.md#notifications) for channels and routes.

## `pentym history <target>`

Shows a target's operations from the repository's journal, oldest first: time, operation, result, duration, who ran it from which host, and the detail (why it failed or was skipped, or what it did). Operations include backups, captures and gaps, verify runs, restores, scheduled runs and their skips, notification attempts, pins and failovers. `--since` (default `30d`) sets how far back; months older than `retention.journal`, which prune summarised, show as totals per operation and result. `--json` prints `{"target", "since", "entries", "summaries"}`, each entry as the journal stores it. It unlocks the repository with any key slot, and exits with code 5 for a target the repository and the config do not know.

## `pentym debug bundle`

Writes a zip archive for a bug report or support request, `pentym-debug-<host>-<time>.zip` in the current directory unless `--output` names another file; it never overwrites one. The archive holds:

| File | What |
| --- | --- |
| `version.json` | pentym's version, commit, Go version and platform |
| `config.yaml` | The configuration as pentym read it, includes and environment overrides applied: secret references only, plaintext secrets as `[plaintext secret]` |
| `doctor.json` | Every `pentym doctor` check |
| `agent.log` | The last 1 MiB of `log.file`, when it is set |
| `journal.json` | The last 7 days of the journal, at most 500 entries, when the repository unlocks with `repository.key` without a prompt |
| `agent-status.json`, `metrics.txt` | The running agent's live status and metrics, when it answers on its control socket |
| `README.txt` | What is in the archive, and why anything is left out |

Every file is scrubbed again of the secrets the configuration's `env:` and `file:` references resolve to, and of anything that looks like a password or credentials in a URL. Journal entries and logs still name targets, hosts, users, tables and times: read the archive before you send it. `--json` prints the path and the files.

## `pentym pin <snapshot>`

Pins a snapshot, by the full ID `pentym list` shows: prune keeps it whatever the retention rules say, until it is unpinned. `--reason` records why, such as `--reason "pre-migration"`; `pentym list` shows it. It unlocks the repository with any key slot and is journaled.

## `pentym unpin <snapshot>`

Unpins a snapshot: from the next prune on, it is kept only if a retention rule keeps it. It is journaled.

## `pentym restore <target>`

Restores a target to just before a point in time and loads the tables or collections you lost back into production, leaving everything else in production as it is. It reads only the repository, never needs the agent, and unlocks the repository with a full key slot.

```
$ pentym restore prod-pg --xid 8812 --table orders
✓ prod-pg: restored public.orders as public.orders_recovered_20261122: 104 rows, as just before transaction 8812 (last change replayed: 14:02:58 WAT)
! prod-pg: left out foreign key orders_customer_id_fkey of public.orders_recovered_20261122, which refers to customers, a table that was not restored
  the restored rows are not checked against customers
→ ALTER TABLE "public"."orders_recovered_20261122" ADD CONSTRAINT "orders_customer_id_fkey" FOREIGN KEY (customer_id) REFERENCES customers(id);

$ pentym restore prod-mg --at "2026-11-22 14:03:12" --collection shop.orders
✓ prod-mg: restored shop.orders as shop.orders_recovered_20261122: 5120 documents, as just before 14:03:12 WAT (last change replayed: 14:03:11 WAT)
```

**The point**, exactly one of:

| Flag | Restores to just before |
| --- | --- |
| `--at <time>` | a time: RFC 3339 (`2026-11-22T14:03:00+01:00`), or `2026-11-22 14:03[:12]` in local time |
| `--xid <id>` | a transaction's commit (Postgres) |
| `--lsn <position>` | a WAL position, such as `0/3A00F128` (Postgres) |
| `--before-event <n>` | an event [`pentym events`](#pentym-events-target) lists, by its number or its id: the commit's WAL position (a dropped database's drop record), or the event's first oplog entry |

pentym picks the newest snapshot taken before the point whose WAL continues, without a break, up to the point, restores it into a side instance (see [tools](../tools.md#restoring-a-snapshot-into-a-side-instance)), and replays the stored WAL to just before the point. For `--xid`, whose time is not known until replay, it replays from the earliest snapshot of the newest unbroken stretch of WAL. A point that cannot be reached, because it is after the newest stored change, before the earliest reachable point, or in a gap, is refused with the gap and the ranges that can be reached ([PTM-6002](../errors/PTM-6002.md), exit 8).

For MongoDB, pentym picks the newest snapshot taken before the point whose stored oplog continues, without a gap, up to the point, restores it into a side instance and replays the stored oplog with `mongorestore --oplogReplay --oplogLimit`. Oplog timestamps count whole seconds, so `--at` is matched against each entry's wall time, to the millisecond: replay stops at the first entry written at or after it. MongoDB targets take only `--at` (and `--before-event`); a standalone server's snapshots have no oplog to replay.

**Before an event.** `--before-event` restores to just before an event, and says which before it starts. Without `--table` or `--collection` it loads what the event affected: the table of a `DROP TABLE` or `TRUNCATE`, or the collection of a `drop`, `renameCollection` or `bulk delete`. Name objects yourself for a dropped database, or restore the whole cluster with `--mode=rewind`; likewise for a table pentym could not name, or a Postgres table in a database other than the target's `database`, which is the one tables are loaded into.

The agent alerts as soon as it sees an event, and stores the log holding it up to about 10 seconds later. If that log is not stored yet, `--before-event` says so and waits up to 30 seconds for it, then restores, or refuses the point as above.

```
$ pentym restore prod-pg --before-event 3
✓ prod-pg: restoring to just before event #3, DROP TABLE public.orders in app at 14:03:12 WAT
✓ prod-pg: restored public.orders as public.orders_recovered_20261122: 5120 rows, as just before event #3, DROP TABLE public.orders in app at 14:03:12 WAT (last change replayed: 14:03:11 WAT)
```

**Loading tables.** `--table` names a table to load, `orders` (schema `public`) or `billing.invoices`; repeat it for more. Each is loaded as `<table>_recovered_<date>`, the date being the restore point's in local time, with `_2`, `_3`… when that name is taken; its indexes and owned sequences get the same suffix, so nothing collides with the live table. With `--in-place` it is loaded under its own name instead, which only works for a table that no longer exists ([PTM-6003](../errors/PTM-6003.md)). Constraints, indexes, owned sequences with their values, defaults and triggers come along. A sequence continues from where replay left it, which can be up to 32 values past the last one used: Postgres writes sequences to the WAL in batches, so any recovery skips some values, but never hands one out twice. Foreign keys to tables that were not restored are left out, and printed with the statement that adds each back. Tables are loaded in one transaction, with the target's restore role (`credentials.restore`), so a failure loads nothing. A table that did not exist at the point is refused ([PTM-6004](../errors/PTM-6004.md)). stdout lists the tables written.

**Loading collections (MongoDB).** `--collection` names a collection to load with its database, `shop.orders`; repeat it for more. It is loaded as `<collection>_recovered_<date>` in the same database, with `_2`, `_3`… when that name is taken, or under its own name with `--in-place`, which only works for a collection that no longer exists ([PTM-6003](../errors/PTM-6003.md)). Its indexes come along. Collections are loaded with the target's restore user (`credentials.restore`); if loading fails, the collections it created are dropped again. A collection that did not exist at the point is refused ([PTM-6004](../errors/PTM-6004.md)). stdout lists the collections written.

**Rewinding the whole cluster.** `--mode=rewind --data-dir <dir>` restores and replays the whole cluster to the point into `<dir>`, an empty or new directory on this machine, then stops it cleanly with the cluster's own configuration files back in place and pentym's side role removed. pentym never stops or writes to production: it prints the steps to replace production's data directory with `<dir>`, which loses every change after the point, so on a terminal it first asks you to type the target's name. A cluster with tablespaces cannot be rewound this way; restore its tables instead.

For MongoDB, the rewind leaves the data directory of a standalone server with only the deployment's own users. To use it, stop every member, put it in place of one member's dbPath, start that member with its usual `--replSet` and run `rs.initiate()`, then empty the other members' dbPath and add them back with `rs.add()`, so they copy it by initial sync. pentym prints these steps.

`--json` prints the snapshot used, where replay stopped, the tables loaded with their row counts or the collections with their document counts, the foreign keys left out, and the rewound directory. The restore is journaled with the restore credential it used.

## `pentym events <target>`

Lists the destructive events the agent detected in a target's WAL or oplog (see [WAL capture](#wal-capture-postgres) and [oplog capture](#oplog-capture-mongodb)), newest first, with the number to give `pentym restore --before-event`. It reads only the repository, never needs the agent, and unlocks the repository with any key slot.

```
$ pentym events prod-pg --since 2h
#   TIME          AT        TYPE        OBJECT
#3  14:03:12 WAT  xid 8812  DROP TABLE  public.orders in app
#2  13:41:07 WAT  xid 8790  TRUNCATE    public.sessions in app
$ pentym restore prod-pg --before-event 3
```

| Flag | Meaning |
| --- | --- |
| `--since <duration>` | only events from this long ago, such as `2h`, `7d` or `1d12h`; every stored event without it |

- **AT** is the event's transaction ID (Postgres) or oplog timestamp (MongoDB, `ts <seconds>:<increment>`). **OBJECT** is a schema-qualified table with the database it was in, a `db.collection`, or a database.
- **Numbers** count the target's stored events from the oldest, `#1`, whatever `--since` shows, so a number stays the same as new events arrive. Once retention removes older events, the numbers of the rest go down. An event recorded late with an earlier time, which can happen within seconds of it, moves the ones after it up by one; `restore` says which event it restores before. `--json` gives each event's `id`, its name in the repository, which never changes and which `--before-event` also takes.
- `--json` writes `{"target": ..., "events": [...]}`, newest first, each with `number`, `id`, `time`, `type`, `object`, `database` (Postgres), `xid`, `lsn`, `oplog_ts` and `position` (where a restore stops).

## `pentym dump <snapshot>`

Exports a snapshot as a plain file, decrypted and reassembled, so the data is never locked in: the database's own tools restore it without pentym (PRD 7.1).

| Snapshot | File |
| --- | --- |
| Postgres | A tar holding the snapshot's archives: `base.tar`, one `<oid>.tar` per tablespace, and `backup_manifest` when the backup has one. This is the layout `pg_basebackup --format=tar` writes to a directory. |
| MongoDB | The `mongodump` archive as stored, which `mongorestore --archive` reads (add `--oplogReplay` for a replica-set snapshot). |

```sh
pentym dump 3f9c2a7d18e04b6f9a1c5d2e7b8f0a14 --output prod-pg.tar
pentym dump 9b1e0c4f7a2d48e6b3c5f1a8d0e7c2b4 | mongorestore --archive --oplogReplay
```

| Flag | Meaning |
| --- | --- |
| `--output <file>` | Write to this file, which must not exist yet. It is created readable only by its owner and removed if the dump fails. |
| `--slot <id>` | Unlock with this key slot |

Without `--output` the dump goes to stdout, which must not be a terminal; `--json` then has nowhere to go, so it needs `--output`. The snapshot ID is the full ID that `pentym list` shows. The dump streams with constant memory, reading chunks in parallel ahead of the writer, and checks every chunk against its ID; it needs a full key slot and is recorded in the journal.

To restore a Postgres dump by hand, unpack it, then restore the archives as you would a tar-format `pg_basebackup`: `base.tar` into an empty data directory and each `<oid>.tar` into its tablespace's directory. The snapshot includes the WAL it needs, which Postgres replays when it starts.

## `pentym agent`

Runs the agent in the foreground until it is stopped with Ctrl-C or `SIGTERM` (SDD 9), or, when the Windows service manager started it, until the service is stopped. To run it as a service, see [`pentym agent install`](#pentym-agent-install).

On start it:

1. opens the repository, refusing a newer format, and unlocks it with `repository.key`; with `agent.write_only` on (the default) it refuses a key slot that can read backups ([PTM-4007](../errors/PTM-4007.md));
2. removes what a crashed run on this machine left behind: side instances and temporary credential files;
3. writes a heartbeat to the repository, then one every 30 seconds;
4. runs a lease loop for every configured target. Exactly one agent captures each target: it holds the target's capture lease, renewing it every 30 seconds, while other agents check it every 15 seconds. If the holder cannot renew for 90 seconds it stops capturing; another agent takes over only after the lease has stood unchanged for 2 minutes, so two agents never capture at once.
5. runs the target's schedules while it holds its lease (see [Schedules](config.md#schedules)): `backup`, `verify` (the `standard` preset), `prune` (the whole repository, without asking) and `check` (a 5% sample of the target's data). At most one of these runs at a time on an agent. Verify, prune and check need a key slot that can read backups, so with an agent slot the agent refuses to start if they are scheduled ([PTM-8003](../errors/PTM-8003.md)).

On a graceful stop it finishes within 30 seconds: it stops scheduled runs (a run cut short is run again by the next lease holder, if still within its grace window) and capture, releases its leases, so a standby takes over at once, and writes a final heartbeat with `state: stopped`. After a crash, the lease expires after 2 minutes and a standby takes over.

`pentym agent reload`, or `SIGHUP` on Linux and macOS, reloads the configuration: new targets start, removed ones stop and release their leases, changed ones restart, targets whose only change is `schedule` or `timezone` take the new schedule without restarting capture, and targets whose settings did not change keep running. A reload cannot switch repositories.

### Control socket

The agent serves JSON over HTTP on a local socket (`agent.socket`; by default `<work_dir>/agent.sock`, or a named pipe on Windows), never on the network. On Linux and macOS it is a Unix socket readable only by the agent's user; on Windows the pipe admits only the agent's user, Administrators and SYSTEM. A socket left by a crashed agent is replaced; a second agent on a live socket is refused.

| Request | Answer |
| --- | --- |
| `GET /v1/status` | Live state: the agent's ID and host, its last heartbeat, the upload queue depth, and per target whether it holds the lease, with the generation, and, while it holds it, its schedules (`schedule`: each job's next run, whether one is running, the last result) and whether its backup is overdue |
| `POST /v1/reload` | Reloads the configuration, as `pentym agent reload` does |
| `POST /v1/backup?target=<name>` | Takes a backup now, as `pentym backup <target> --now` does |
| `GET /health` | 200 while the process runs |
| `GET /ready` | 200 once the agent has started and until it begins to stop; 503 otherwise |
| `GET /metrics` | Prometheus metrics |
| `/debug/pprof/` | Go profiling, only with `agent.debug.pprof: true` |

It can be read with curl: `curl --unix-socket <work_dir>/agent.sock http://agent/v1/status`.

`agent.health_listen` opens an extra TCP port serving only `/health`, `/ready` and `/metrics`, for probes and Prometheus; no control request is ever reachable over the network.

Commands that use the socket fall back to the repository when no agent answers: they say "agent not reachable" with the newest heartbeat (when `repository.key` lets them read it without asking for a passphrase) and exit with code 5. Whether an agent is alive is judged from its heartbeat and lease in the repository, never from the socket.

Logs go to stdout: JSON for services, text in a terminal (`--log-format` overrides).

### WAL capture (Postgres)

While the agent holds a Postgres target's lease, it streams the target's WAL from a physical replication slot (`targets.<name>.slot`, default `pentym_<target>`), connecting as `credentials.replication` or, without it, `credentials.backup`. It creates the slot if it does not exist.

- Each completed WAL segment is stored as its own object as it fills; the segment in progress is stored every 10 seconds while new WAL arrives, and once more when the agent stops (as a `.partial`), so the recovery point is seconds.
- After each stored piece the agent writes a checkpoint carrying its lease generation, and only then tells Postgres the WAL is stored, so the slot frees only WAL that is safe in the repository. A restarted agent, after a crash or `kill -9`, resumes from the checkpoint; WAL stored twice is harmless.
- Timeline switches (after a failover) are followed, and each timeline's history file is stored.
- **Gaps.** If the WAL since the checkpoint can no longer be streamed (the slot was dropped or invalidated by `max_slot_wal_keep_size`, or the server removed the WAL), the agent records a gap in the repository and the journal, logs an error, counts it in `pentym_job_failures_total{job="capture"}`, and takes a base backup so recovery starts again after the gap. An invalidated slot is replaced; a slot that still holds WAL is never dropped.
- When capture starts with no checkpoint at all, the agent takes a base backup, once, so that recovery can start from captured WAL.
- **Monitoring.** Every 30 seconds the agent checks how much WAL the slot makes the server keep, and how far capture lags, and publishes `pentym_pg_slot_retained_wal_bytes` and `pentym_capture_lag_seconds`. It logs a warning or an error when a condition crosses a threshold, and again when it clears:

| Condition | Warning | Critical |
| --- | --- | --- |
| Capture lag | 5 min | 15 min |
| Retained WAL, `max_slot_wal_keep_size` set | 50% of it | 80% of it |
| Retained WAL, no limit set | 10 GB | 50 GB, with the advice to set `max_slot_wal_keep_size` |

A slot keeps WAL until the agent stores it, so a stopped agent makes the server keep WAL until it returns. Set `max_slot_wal_keep_size` so a long outage cannot fill the server's disk; the slot is then invalidated instead, which the agent reports as a gap. Alert delivery (webhooks, Slack) and configurable thresholds come with notifications.

**Event detection.** As WAL arrives, the agent finds `DROP TABLE`, `TRUNCATE` and `DROP DATABASE` in it, records each in the repository with its transaction ID, WAL position and time, logs a warning, and counts it in `pentym_events_detected_total`. The WAL holds no SQL, so pentym reads commit records:

- A commit lists the relations whose statistics it drops, which are exactly the relations it drops: a table among them is a `DROP TABLE`, its TOAST table and indexes included.
- A table that keeps its oid while the commit removes its storage was truncated, or rewritten (`VACUUM FULL`, `CLUSTER`, an `ALTER TABLE` that rewrites the table) or moved (`ALTER TABLE ... SET TABLESPACE`). pentym reads the catalog right after the commit: a rewrite swaps in a temporary table the commit drops, and a move changes the tablespace. Only a `TRUNCATE` is reported. `REINDEX`, views, temporary tables and system catalogs never are.
- A database drop is placed at its drop record, not its commit: the database's files are gone from that record on.

To name tables, which the WAL refers to by number, the agent keeps a **catalog timeline**: every 30 seconds, at each base backup, and right after a commit that may be a `TRUNCATE`, it reads every database that allows connections, as `credentials.backup` (which needs `CONNECT`, granted to `PUBLIC` by default), and stores the catalog in the repository when it changed. A table created and dropped between two reads is reported as an unknown table created after the last read, with its oid; a database the backup role cannot connect to is still listed, and its tables' events are unnamed. Only commits from the checkpoint on, or on a first start from the moment capture starts, are events: capture also receives older WAL, from the start of a WAL segment and, for a new slot, from the server's last checkpoint, written before pentym was watching. An event found again when capture resumes is stored once. [`pentym events`](#pentym-events-target) lists them.

### Oplog capture (MongoDB)

While the agent holds a MongoDB target's lease, it tails the replica set's oplog, `local.oplog.rs`, with a tailable cursor (not a change stream, whose output `mongorestore --oplogReplay` cannot replay), connecting as `credentials.replication` or, without it, `credentials.backup`. The user needs `read` on the `local` database, which the backup user already has. A standalone server has no oplog: the agent holds its lease without capturing and says so, and its snapshots allow no point-in-time recovery.

- Entries are stored in batches, each its own object holding the entries as they are in the oplog, BSON documents one after another (the format of `mongodump`'s `oplog.bson`). A batch is stored after 10 seconds, 16 MiB or 10,000 entries, whichever comes first, and once more when the agent stops, so the recovery point is seconds.
- Only entries a majority of the replica set has written are stored, so a failover never rolls back a stored entry. While the set has no majority, capture waits, and its lag grows.
- After each stored batch the agent writes a checkpoint at the batch's last entry, carrying its lease generation. A restarted agent resumes after the checkpoint; a batch stored twice is harmless.
- **Rollover.** The oplog is a fixed size: when the agent has been stopped, or falls behind, for longer than the oplog reaches back, entries it has not stored are overwritten. If the oplog's oldest entry is newer than the checkpoint, or it rolls past capture while capture reads it, the agent records a gap, logs an error, counts it in `pentym_job_failures_total{job="capture"}`, and takes a base backup, as for Postgres.
- When capture starts with no checkpoint at all, it starts from the newest entry and the agent takes a base backup, once.
- **Monitoring.** Every 30 seconds the agent checks how far back the oplog reaches (its window) and how far capture lags, and publishes `pentym_mongo_oplog_window_seconds` and `pentym_capture_lag_seconds`, with the same logging as for Postgres:

| Condition | Warning | Critical |
| --- | --- | --- |
| Capture lag | 5 min | 15 min |
| Oplog window | under 24 h | under 6 h, or capture lag over half the window |

The window is how long an agent can be stopped before capture loses entries. For a full oplog it is the time between its oldest and newest entries. While the oplog still has room, as on a new replica set, pentym estimates it from how fast the oplog has filled so far, up to 30 days. Enlarge the oplog with `replSetResizeOplog` if it holds less than a day.

**Event detection.** As entries arrive, the agent finds destructive operations in them, also inside `applyOps` (transactions and batched deletes), records each in the repository with its oplog timestamp and wall time before the batch holding it is stored, logs a warning, and counts it in `pentym_events_detected_total`:

| Type | Object | Found from |
| --- | --- | --- |
| `drop` | `db.collection` | a `drop` command; also the collection a `renameCollection` with `dropTarget` replaced |
| `dropDatabase` | the database | a `dropDatabase` command. MongoDB first drops each collection; those drops are folded into the one event, placed at the first of them |
| `renameCollection` | the collection renamed, `db.collection` | a `renameCollection` command |
| `bulk delete` | `db.collection` | 1,000 deletes on one collection, each within 10 seconds of the one before, placed at the first; one event per burst |

- An event is placed at the entry a restore must stop before.
- A time-series collection is reported by its own name, not its buckets'.
- Not reported: the `local` and `config` databases; system collections; the temporary collections `$out` and `mapReduce` write before replacing their output; and bursts on a collection that expires documents itself (a TTL index, or a time-series collection's `expireAfterSeconds`), which the agent checks as `credentials.backup` when a burst reaches 1,000. If that check fails, the burst is reported. A user's own mass delete on such a collection is not reported either.
- A rename between databases is reported as a `drop` of the source (and of the target, if it existed): MongoDB copies the collection, then drops the source.
- A collection drop is held until something else happens in its database, or until its batch is stored, so that a `dropDatabase` can claim it.
- A burst is counted from when the agent began capturing: one split by an agent restart is counted afresh in each part, and is reported only if one part reaches 1,000.

[`pentym events`](#pentym-events-target) lists them.

## `pentym status`

Shows every configured target's real protection, read from the repository, so it works without an agent and from any machine that can read the repository, with any key slot.

```
TARGET    ENGINE       AGENT              PITR WINDOW                LAST VERIFY
prod-pg   postgres 17  ✓ capturing (4s)   7d 0h · up to 4s ago      ✓ standard · 2d 3h ago
prod-mg   mongodb 8.0  ✗ stale (2h 14m)   6d 22h · up to 14:02 WAT  —

✗ prod-mg: agent last seen 2h 14m ago on db2; changes since 14:02 WAT are not protected
→ pentym catch-up prod-mg
```

- **AGENT** is the agent holding the target's capture lease and how long ago it wrote its last heartbeat: `capturing`, `stale` (a warning from 5 minutes, critical from 15), `stopped` (the lease was released), or `none` (no agent has captured the target). A stale or stopped agent comes with the `pentym catch-up` command to run.
- **PITR WINDOW** is the window point-in-time recovery actually covers, and how recent its newest point is. It runs from the end of the earliest snapshot whose log was captured, through the stored WAL or oplog without a break, to the newest stored change; a missing WAL segment or a recorded gap ([PTM-5001](../errors/PTM-5001.md)) breaks it. When a gap makes it shorter than `retention.pitr_window`, status says so: "configured 7d 0h, actual 2d 4h (gap at 2026-11-21 03:12 WAT)". A MongoDB standalone server shows `snapshots only`.
- Postgres times inside the window come from when WAL was stored (every 10 seconds while capture runs), MongoDB times from the oplog itself. Postgres WAL is measured with the cluster's WAL segment size, which snapshots record; older snapshots without it count as the default 16 MiB.
- **LAST VERIFY** is the target's newest [`pentym verify`](#pentym-verify-target) run: its preset and how long ago it ended, or the level it failed at. A failed run also prints a message ([PTM-7005](../errors/PTM-7005.md)) until a later run passes.
- **Dead-man's switch.** For a target with a timed backup schedule (`schedule.backup`), status reports a critical message when its newest snapshot is older than the schedule allows: 1.5× the interval, and at least the interval plus 1 hour ([PTM-8002](../errors/PTM-8002.md)). It reads only the repository, so it covers backups run from cron as well as the agent's.
- It warns when the repository has only one full key slot ([PTM-4006](../errors/PTM-4006.md)).
- **Automatic catch-up.** With `catch_up.auto: true`, status runs `pentym catch-up` itself for a target whose agent is stopped or stale and that has been captured before (it needs the database's capture credential, as catch-up does). Catch-up takes the lease only once it has expired, so it may wait up to 2 minutes. Without the setting, status only prints the command.
- `--live` also asks the agent on this machine, through its control socket, for each target it holds: capture lag, the WAL the replication slot retains (with `max_slot_wal_keep_size`) or the oplog window, and its upload queue. When the agent does not answer, status says so and shows what the repository holds.
- `--json` prints all of it, with times in RFC 3339 UTC; `last_verify` is `{"snapshot", "preset", "passed", "failed_level", "time"}`, or `null` before the first verify; `dead_man` is `{"schedule", "allowance_seconds", "last_backup", "deadline", "overdue"}` for a target with a timed backup schedule, and `null` otherwise.

## `pentym verify <target>`

Proves that a target's latest snapshot, or `--snapshot <id>`, restores, at the levels of a preset (PRD 7.11):

| Level | Checks |
| --- | --- |
| L0 repository integrity | `pentym check`, limited to the target: its objects exist, its index entries are consistent, and a sample of its packs and log segments (all of them in `deep`) decrypt and match their IDs. A key slot unlocked to get this far |
| L1 reassembly | every stream of the snapshot is read back in full, each chunk checked against its ID, and is as long as recorded and the archive the engine wrote: Postgres base and tablespace archives read to their end, the base archive holding `PG_VERSION`, `backup_label` and `global/pg_control` (which Postgres sends last), and a backup manifest; a MongoDB mongodump archive parses with every namespace complete |
| L2 boot | the snapshot is restored into a side instance, as `pentym restore` does, with all the WAL or oplog stored after it replayed, and the instance starts and takes queries. A snapshot with no log stored after it (no capture, or a MongoDB standalone server) is restored alone |
| L3 recovery point | the side instance reached exactly where the stored log ends, which pentym reads from the log itself. Postgres: `pg_last_wal_replay_lsn()` is the end of the last complete WAL record, and `pg_last_xact_replay_timestamp()` the time of the last commit or abort in the last two stored segments, when they hold one. MongoDB: the last oplog entry applied is the last one stored, by timestamp and wall time. With no log after the snapshot, the snapshot's own end |
| L4 contents | the snapshot restored alone, in a side instance of its own with no log after it replayed, holds what the inventory recorded at backup time: every database, with its tables (Postgres), or collections and views (MongoDB), within 10% or 1, and its estimated rows or documents within 10% or 1,000, whichever is more (the database changes while a backup runs). It is compared at the snapshot's own point because the log after it holds every change made since, which no tolerance could allow for; a snapshot with no log after it reuses L2's instance. Then `pg_amcheck` (heap and B-tree indexes, creating the `amcheck` extension in the side instance) or `validate` checks a random 10% of the tables or collections, at least one, or all of them in `deep` |
| L5 random point | a restore to a random time in the target's point-in-time window (as `pentym status` shows it) works and stops before that time, which proves the log continuous there. A target with no window has nothing to test, and passes |

**The canary** (opt-in: `targets.<name>.canary`, see [config](config.md)). While it captures a target with the canary on, the agent updates a one-row `pentym.canary` table or collection every interval (default 60 seconds), as `credentials.canary`: a number that grows by one, and the server's clock. A failed update is logged once, and again when updates work; it never stops capture. Each snapshot records whether the canary was on. Verify then reads the restored canary at L3, where replay stopped at the end of the stored log, and at L5, at the random time:

- it must not be from after where replay stopped, whether or not the canary is on;
- if the canary was on when the snapshot was taken, and replay stopped at least an interval and 30 seconds after the snapshot, it must be there, and at most an interval and 30 seconds older than where replay stopped. A stale canary means writes made after it are missing from the stored log, or the agent stopped updating it.

| Preset | Levels |
| --- | --- |
| `quick` | L0 on a 5% sample, L1 |
| `standard` (the default) | L0 on a 5% sample, L1 to L3, L4 on a 10% sample |
| `deep` | every level; L0 reads every pack and log segment, L4 checks every table or collection |

```
$ pentym verify prod-pg --level quick
LEVEL  RESULT    TIME  CHECKED
L0     ✓ passed  2s    3 snapshots, 2 of 31 packs read, 4096 chunks verified, 12 of 240 log segments read
L1     ✓ passed  41s   3 streams, 2147483648 bytes, reassembled and checked
✓ prod-pg: snapshot 3f9c2a7d0b1e4c5a8d6f2e1b0a9c8d7e verified (quick: L0, L1)
```

- Levels run in order, and a failed level ends the run. A failure exits with code 7 ([PTM-7005](../errors/PTM-7005.md)) and prints what failed.
- L2 to L5 need what `pentym restore` needs: an instance provider (`instance_provider`: Docker, or the database's binaries in `tools`) and disk for a side instance the size of the database, in `work_dir`; Postgres also needs `pg_amcheck` of at least the server's version in `tools.postgres` or on PATH. The side instances are removed when the run ends, however it ends, and production is never touched. If this machine cannot start a side instance, or lacks a client tool, verify stops with the reason and records nothing: that says nothing about the snapshot.
- **Verified.** Every run is recorded in the repository, passed or failed, and journaled; a passed run marks the snapshot verified, which retention relies on, and `pentym status` shows the last run. `pentym_verify_last_result{target, level}` is 1 after a pass and 0 after a failure, `level` being the preset.
- `--time-limit` (default `6h`) fails the run once it takes longer. It reads only the repository, never production, and holds a shared lock so prune cannot remove what it reads. It needs a full key slot.
- `--json` prints `target`, `snapshot`, `preset`, `passed`, `levels` (each with `level`, `passed`, `summary`, `problems` and `duration_seconds`) and `run_id`, and exits as above.

## `pentym catch-up <target>`

Stores the WAL or oplog a target's server still retains while no agent captures it, then exits: by hand, from cron, or from a standby machine. Postgres keeps WAL for pentym's replication slot, and MongoDB keeps oplog entries until the oplog rolls over, so catch-up fills the recovery window back up to where the server stands when it starts.

```
$ pentym catch-up prod-pg
✓ prod-pg: caught up to 1/0/9A000148: stored 12 segments, 186 MiB in 41s
```

- **Only when no agent captures.** It takes the target's capture lease first: at once if the lease was released (a graceful stop), after the lease has stood unchanged for 2 minutes if an agent crashed (it says it is waiting). If an agent renews the lease meanwhile, that agent is capturing, and catch-up stores nothing and exits with code 1 ([PTM-8001](../errors/PTM-8001.md)). It releases the lease when it exits, so an agent that starts later takes over at once.
- It stores the log from the last checkpoint up to the server's position when it started, as the agent does (Postgres WAL segments and a final partial segment; MongoDB oplog batches of entries a majority has written), and writes a checkpoint after each. It connects as `credentials.replication` or, without it, `credentials.backup`, and unlocks the repository with any key slot, an agent slot included.
- **Gaps.** If the log since the checkpoint is gone (the slot was dropped or invalidated by `max_slot_wal_keep_size`, or the oplog rolled over), it records the gap in the repository and the journal, stores what the server still has, reports the gap and exits with code 8 ([PTM-5001](../errors/PTM-5001.md)). Unlike the agent it does not take a base backup itself; run `pentym backup <target>` so recovery starts again after the gap.
- A target with no log to capture (a standalone MongoDB server) exits with code 10.
- `--json` prints the report: the checkpoint before and after, the server position drained to, the segments and bytes stored, the lease generation and wait, and the gap, if any.

## `pentym agent install`

Registers `pentym agent` with the system's service manager (PRD 7.14, SDD 9.7). It reads the config file that `--config`, `PENTYM_CONFIG` or the platform's default names, records that path in the service, and needs root (`sudo`) or, on Windows, an elevated administrator. It does not start the agent: `pentym agent start` does.

| Platform | Service | Runs as | Config | work_dir and logs |
| --- | --- | --- | --- | --- |
| Linux | systemd unit `/etc/systemd/system/pentym.service`: `Restart=on-failure`, `TimeoutStopSec=45` | `pentym`, created as a system user when missing | `/etc/pentym/config.yaml`, made readable by `pentym` only | `/var/cache/pentym/work`; logs to the journal (`journalctl -u pentym`) |
| macOS | launchd daemon `/Library/LaunchDaemons/pentym.plist`: `KeepAlive`, `ExitTimeOut` 45 | `_pentym`, created as a hidden system user (ID 300-499) when missing | `/usr/local/etc/pentym/config.yaml`, made readable by `_pentym` only | under `/usr/local/var/pentym`; logs to `/usr/local/var/log/pentym/agent.log` |
| Windows | service `pentym`, started automatically, restarted on failure | the virtual account `NT SERVICE\pentym` | `%ProgramData%\pentym\config.yaml`; the account gets read access to the directory | the account's local application data; warnings and errors in the Event Log |

- On Linux, systemd also creates `/run/pentym` for the service: set `agent.socket: /run/pentym/agent.sock`, so `pentym status --live` and `backup --now` from other users find the agent (install reminds you).
- Install also makes each existing file a `file:` reference in the config names (such as the `agent.key` that `init` saved) readable by the service user only; on Windows it grants the account read access. The service user also needs the local repository directory, if any: give it access. Scheduled `verify` starts side instances, so it also needs Docker access or local server binaries.
- `--print` prints the service files instead of installing them (on Windows, a PowerShell script doing the same), for configuration management; it needs no privileges. `--json` prints what install did, or with `--print` the files.
- Upgrades: stop, replace the binary, start. A binary moved to another path needs `pentym agent install` again.

## `pentym agent uninstall`, `start`, `stop`

`uninstall` stops the service and removes it; the service user, the config and the agent's data are left in place, and the repository is not touched. `start` and `stop` start and stop the installed service; on stop the agent finishes its graceful shutdown within 30 seconds, and the service manager waits 45. All three need root or an administrator.

## `pentym agent reload`

Asks the running agent to reload its configuration through the control socket, and prints what changed: targets added, removed, restarted, rescheduled and unchanged (`--json` for the lists). Without a running agent it exits with code 5.
