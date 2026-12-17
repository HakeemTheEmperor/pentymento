# Defaults

Every value pentym uses when you set nothing, in one place. Values you can change link to their key in [Configuration](config.md); the others are fixed in v1.

## Files and paths

| What | Default |
| --- | --- |
| Config file | `$PENTYM_CONFIG`, else `/etc/pentym/config.yaml` (Linux), `/usr/local/etc/pentym/config.yaml` (macOS), `%ProgramData%\pentym\config.yaml` (Windows); `--config` overrides both |
| [`work_dir`](config.md#side-instances) | `pentym/work` in the user's cache directory; `/var/cache/pentym/work` for the Linux service |
| [`agent.socket`](config.md#agent) | `<work_dir>/agent.sock`; `\\.\pipe\pentym-agent` on Windows |
| Repository created by the `init` wizard | `/var/lib/pentym/repository` (Linux), `/usr/local/var/pentym/repository` (macOS), `%ProgramData%\pentym\repository` (Windows) |

## Targets

| Key | Default |
| --- | --- |
| [`sslmode`](config.md#keys) | `prefer`. [`pentym doctor`](commands.md#pentym-doctor-target) fails it for a server on another host |
| [`uri`](config.md#keys) (MongoDB) | `mongodb://localhost:27017` |
| [`slot`](config.md#keys) (Postgres) | `pentym_` and the target name, with `-` turned into `_` |
| [`max_rate`](config.md#keys) | No cap; `init` sets `50MB/s` when pentym runs on the database host |
| [`fast_checkpoint`](config.md#keys) (Postgres) | `false`: base backups wait for a spread checkpoint |
| [`timezone`](config.md#schedules) | `UTC` |
| [`schedule.*`](config.md#schedules) | None: the agent runs no job; `init` sets `backup: daily 02:00` when you choose the agent |
| [`canary.enabled`](config.md#keys), `canary.interval` | Off; 60 s when on, at least 10 s |
| [`instance_provider`](config.md#side-instances) | `[docker, local]` |

## Retention

| Key | Default |
| --- | --- |
| [`retention.pitr_window`](config.md#retention) | `7d` |
| `retention.snapshots.keep_last`, `keep_daily`, `keep_weekly`, `keep_monthly`, `keep_yearly` | 3, 7, 4, 6, 0 |
| `retention.snapshots.keep_within` | Off |
| `retention.events` | `90d`, and never less than the log events point into |
| `retention.journal` | `365d`, then summarised by month |
| Always kept | Pinned snapshots, each target's newest, its newest verified, and its anchor |
| Prune refuses to delete a target's snapshots | When its last 3 backups failed |
| Prune never deletes a pack younger than | The larger of 24 hours and twice the longest backup run |
| A lock record counts as left by a crashed process after | 30 minutes without a refresh |

## Agent

| What | Default |
| --- | --- |
| [`agent.write_only`](config.md#agent) | `true`: the agent refuses a key slot that can read backups |
| [`agent.health_listen`](config.md#agent) | Off |
| Heartbeat | Every 30 s |
| Capture lease | Renewed every 30 s; checked by others every 15 s; the holder stops capturing after 90 s without renewing; another agent takes over after the lease stood unchanged for 2 min, or at once after a graceful stop |
| Graceful stop | 30 s; service managers wait 45 s |
| Postgres WAL | Completed segments stored as they fill; the segment in progress every 10 s |
| MongoDB oplog | A batch every 10 s, 16 MiB or 10,000 entries, whichever comes first |
| Catalog timeline (Postgres) | Read every 30 s, at each base backup, and after a commit that may be a `TRUNCATE` |
| Bulk delete (MongoDB) | 1,000 deletes on one collection, each within 10 s of the one before |
| Monitoring | Every 30 s |
| Capture lag | Warning 5 min, critical 15 min |
| Retained WAL, `max_slot_wal_keep_size` set | Warning at 50% of it, critical at 80% |
| Retained WAL, no limit | Warning 10 GB, critical 50 GB |
| Oplog window | Warning under 24 h, critical under 6 h, or capture lag over half the window; estimated, up to 30 days, while the oplog is not full |
| Schedule jitter | Below the smaller of 5 min and 10% of the interval |
| Missed-run grace window | The smaller of 6 h and half the interval |
| Dead-man's switch | Overdue after 1.5 × the backup interval, and at least the interval plus 1 h |
| [`catch_up.auto`](config.md#keys) | `false` |

## Notifications

| What | Default |
| --- | --- |
| Routes | None: every `slack` and `webhook` channel gets every alert of `warning` and above |
| [`min_severity`](config.md#notifications) | `warning` |
| Heartbeat channel `jobs` / `targets` | `[backup]` / every target |
| `notify.redact_object_names` | `false` |
| Alert hold / resolve | Conditions hold 2 min before alerting and stay clear 5 min before resolving; repeats within 1 h are grouped |
| Delivery | Retried from 1 s, doubling to 5 min, given up after 24 h; a command spends at most 10 s delivering |

## Verify, check and doctor

| What | Default |
| --- | --- |
| [`pentym verify --level`](commands.md#pentym-verify-target) | `standard`: L0 on a 5% sample, L1 to L3, L4 on a 10% sample |
| `pentym verify --time-limit` | `6h` |
| [`pentym check --sample`](commands.md#pentym-check-target) | 5% of packs and log segments, at least one of each |
| Scheduled verify / check | The `standard` preset / a 5% sample |
| `pentym doctor` | 30 s per target |
| `pentym history --since` | `30d` |

## Storage and data

| What | Default |
| --- | --- |
| Chunks | FastCDC, 256 KiB minimum, 1 MiB average, 4 MiB maximum |
| Compression | zstd at its default level (about level 3); a chunk is stored raw when zstd would save under 3% |
| Packs | Closed at 16 MiB, so 16 to 20 MiB |
| S3 uploads | One request up to 16 MiB, then 16 MiB parts; at most 16 requests at once; retried with backoff from 1 s to 5 min, also when a connection stays silent for 2 min |
| Key slots (Argon2id) | 64 MiB, 3 passes, 4 lanes, a 16-byte random salt |

## Logs

| Key | Default |
| --- | --- |
| `--log-format` | Text in a terminal, JSON otherwise |
| [`log.file`](logging.md#log-file) | Off |
| `log.max_size_mb`, `log.max_files` | 50, 5 |
