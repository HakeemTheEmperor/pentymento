# Troubleshooting

Start with:

```sh
pentym doctor <target>
```

It checks the tools, the side-instance providers, the repository and its storage, and connects as each of the target's roles, saying what is wrong and what to run for each failing row. Every pentym message that can go wrong carries a message ID, such as `PTM-2001`; `-v` shows it, and the [message reference](../errors/README.md) has a page for each, with its cause, impact and fix.

## Common problems

| Symptom | Likely cause | See |
| --- | --- | --- |
| `cannot connect to Postgres as pentym_backup` | Wrong host, port or password; `pg_hba.conf` has no line for the role or this host | [PTM-2001](../errors/PTM-2001.md), [Minimal roles](minimal-roles.md) |
| `the server refuses replication connections` | `pg_hba.conf` needs a separate line for the `replication` database | [PTM-2006](../errors/PTM-2006.md) |
| `lacks the REPLICATION attribute` | The backup or replication role was created without it | [PTM-2003](../errors/PTM-2003.md) |
| `wal_level is minimal` | Postgres needs `wal_level = replica` and a restart | [PTM-2005](../errors/PTM-2005.md) |
| `cannot connect to MongoDB` | The URI, the user or its password, or the TLS settings | [PTM-2007](../errors/PTM-2007.md) |
| `cannot unlock the repository: no terminal…` | A command run from cron, CI or a service needs `repository.key` | [PTM-4004](../errors/PTM-4004.md) |
| `the agent's key slot can read backups` | It was given a full slot; give it an agent slot (`pentym key add --agent`) | [PTM-4007](../errors/PTM-4007.md) |
| `no instance provider could start postgres 17` | Restore and verify need Docker, or the server binaries of the backup's version (and Postgres refuses to run as root) | [PTM-6001](../errors/PTM-6001.md) |
| `a gap in captured log` | The agent was down longer than the server kept WAL (`max_slot_wal_keep_size`) or the oplog reached back | [PTM-5001](../errors/PTM-5001.md) |
| `the last successful backup ended … ago` | The dead-man's switch: scheduled backups stopped | [PTM-8002](../errors/PTM-8002.md) |
| `cannot restore to …: it falls in a gap` | The recovery window does not reach that point; status shows the reachable ranges | [PTM-6002](../errors/PTM-6002.md) |
| `the storage does not honour conditional create` | The bucket or filesystem lacks `If-None-Match` or exclusive create; locks use a weaker fallback | [PTM-3005](../errors/PTM-3005.md) |
| `the repository is locked` | A backup or prune holds the lock; a crashed holder's lock expires after 30 minutes | [PTM-3004](../errors/PTM-3004.md) |

## The agent

- **Is it running and capturing?** `pentym status` reads the repository: the AGENT column shows who holds each target's lease and when it last wrote a heartbeat. `pentym status --live` also asks the agent on this machine for capture lag, retained WAL or the oplog window.
- **Its log.** Linux: `journalctl -u pentym`. macOS: `/usr/local/var/log/pentym/agent.log`. Windows: the Application event log, source `pentym`. Set `log.file` for a JSON log file anywhere.
- **It stopped capturing after a while.** Another agent may have taken the lease; `pentym history <target>` lists failovers and gaps. A holder that cannot reach the storage for 90 seconds steps down on purpose.
- **After downtime.** Postgres keeps WAL for the slot and MongoDB keeps oplog until it rolls over: `pentym catch-up <target>` stores what is still there, or the agent does when it starts.

## Restores and verification

- **Disk.** A side instance needs about the database's size in `work_dir`. Point `work_dir` at a large disk.
- **Versions.** The side instance runs the backup's exact Postgres major or MongoDB release. With Docker, pentym pulls the official image; locally, list the binaries' directories under `tools`. `pentym doctor` shows what each provider can start.
- **The restore role.** Loading into production needs `credentials.restore`, with create rights in the schema ([PTM-2013](../errors/PTM-2013.md)).
- **Leftovers.** A crashed restore can leave a side instance; the next pentym run on the machine removes it.

## Getting help

```sh
pentym debug bundle
```

writes a zip with the version, the config (secret references only), every `doctor` check, recent agent logs and the journal, scrubbed of secrets. Read it before sharing it: it still names hosts, targets and tables. Open an issue at [github.com/HakeemTheEmperor/pentymento](https://github.com/HakeemTheEmperor/pentymento/issues), and report security problems as [SECURITY.md](../../SECURITY.md) says, never in a public issue.

## Limitations

- `doctor` cannot see everything: firewalls between hosts, storage quotas and disk space on the database host are yours to check.
- Message IDs are stable, but message wording may improve between releases; match on the ID in scripts, or on `--json` output.
