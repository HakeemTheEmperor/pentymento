# Configuration

pentym reads one YAML config file, plus any files it includes, and applies environment overrides on top.

## Where the file is

pentym uses the first of:

1. `--config <path>`
2. the `PENTYM_CONFIG` environment variable
3. the default for the system:

| System | Path |
| --- | --- |
| Linux | `/etc/pentym/config.yaml` |
| macOS | `/usr/local/etc/pentym/config.yaml` |
| Windows | `%ProgramData%\pentym\config.yaml` |

## Keys

Unknown keys are rejected with the file and line, so a misspelt key never passes silently.

| Key | Meaning |
| --- | --- |
| `include` | Files applied before this one (see below) |
| `allow_plaintext_secrets` | Allow secret values written in the file; default `false` |
| `repository.path` | The repository directory on local storage; must be absolute |
| `repository.s3.bucket`, `.prefix` | The S3 bucket holding the repository, and an optional prefix ("directory") inside it. Set `repository.path` or `repository.s3`, not both |
| `repository.s3.region` | The bucket's region; S3-compatible services expect a fixed value, such as `us-east-1` or `auto` |
| `repository.s3.endpoint` | An S3-compatible service's URL; empty means AWS. It must use `https`, except on the loopback interface |
| `repository.s3.path_style` | Put the bucket in the URL path rather than the host name, as MinIO and some other services need; default `false` |
| `repository.s3.credentials.access_key_id`, `.secret_access_key` | [Secret references](#secrets) to static keys; leave both out to use the AWS default credential chain |
| `repository.key` | A [secret reference](#secrets) to what unlocks a key slot when there is no terminal to ask in |
| `targets.<name>.engine` | `postgres` or `mongodb` |
| `targets.<name>.host`, `.port`, `.database` | Where the Postgres server is; `host` may be a Unix socket directory; empty values use the libpq defaults |
| `targets.<name>.sslmode` | `disable`, `allow`, `prefer` (default), `require`, `verify-ca` or `verify-full` |
| `targets.<name>.sslrootcert`, `.sslcert`, `.sslkey` | Certificate and key files, absolute paths |
| `targets.<name>.uri` | Where the MongoDB server or replica set is: a connection string such as `mongodb://db1:27017,db2:27017/?replicaSet=rs0&tls=true`, or `mongodb+srv://…`; default `mongodb://localhost:27017`. It must not hold a user name or password. MongoDB targets only; Postgres targets use `host`, `port` and `database` |
| `targets.<name>.credentials.backup.user` | The role (Postgres) or user (MongoDB) base backups connect as. Postgres needs `REPLICATION`; MongoDB needs the `backup` role and read on `local`. Leave it out for MongoDB x.509 (`authMechanism=MONGODB-X509` in `uri`) |
| `targets.<name>.credentials.backup.password` | A [secret reference](#secrets) to its password; leave it out for certificates, peer authentication or `.pgpass` |
| `targets.<name>.credentials.replication.user`, `.password` | The role log capture connects as: for Postgres it needs `REPLICATION`, as `pentym_repl`; for MongoDB it needs `read` on the `local` database. When unset, capture uses `credentials.backup` |
| `targets.<name>.credentials.restore.user`, `.password` | The role or user `pentym restore` loads tables or collections into production as, such as `pentym_restore`. Postgres: it needs to create tables in the target schema, and nothing more. MongoDB: the built-in `restore` role; a client certificate (`authMechanism=MONGODB-X509` in `uri`) needs no user. There is no fallback: the backup role must not be able to write |
| `targets.<name>.canary.enabled` | Turns on the canary (off by default; it writes to production): while it captures the target, the agent updates a one-row `pentym.canary` table (Postgres, in the target's `database`) or the `pentym` database's `canary` collection (MongoDB) every interval, and `pentym verify` checks the restored canary is recent. See [verify](commands.md#pentym-verify-target) |
| `targets.<name>.canary.interval` | How often the canary is updated; default `60s`, at least `10s` |
| `targets.<name>.credentials.canary.user`, `.password` | The role or user the agent writes the canary as, such as `pentym_canary`; required when the canary is on, unless MongoDB authenticates with a client certificate. It needs to write the canary and nothing more. Postgres: `CREATE ROLE pentym_canary LOGIN PASSWORD '…'; GRANT CREATE ON DATABASE app TO pentym_canary;`, so the agent can create the `pentym` schema and table on its first update (or create them yourself and grant `INSERT, UPDATE, SELECT` on `pentym.canary` instead). MongoDB: `db.getSiblingDB("admin").createUser({user: "pentym_canary", pwd: "…", roles: [{role: "readWrite", db: "pentym"}]})` |
| `targets.<name>.max_rate` | The most base backups read the database per second, such as `50MB/s`, so a backup on the database host leaves it disk bandwidth: `kB/s`, `MB/s` or `GB/s`, where, as in `postgresql.conf`, each unit is 1024 of the one before; from `32kB/s` to `1GB/s`. Postgres reads no faster (`BASE_BACKUP MAX_RATE`, or `pg_basebackup --max-rate`); for MongoDB pentym reads `mongodump`'s output no faster, which slows it. Empty means no cap; `pentym init` sets `50MB/s` when pentym runs on the database host |
| `targets.<name>.fast_checkpoint` | Postgres: `true` makes a base backup ask for an immediate checkpoint (`BASE_BACKUP CHECKPOINT 'fast'`, or `pg_basebackup --checkpoint=fast`), so it starts at once at the cost of a burst of writes. Default `false`: the checkpoint is spread, as `pg_basebackup`'s is, and on a busy server a backup may wait up to `checkpoint_timeout` × `checkpoint_completion_target` (13.5 minutes with Postgres's defaults) before it starts. Not for MongoDB targets |
| `targets.<name>.schedule.backup`, `.verify`, `.prune`, `.check` | When the agent runs each job on the target; see [Schedules](#schedules). Empty means the agent does not run it |
| `targets.<name>.timezone` | The IANA time zone schedule times are in, such as `Africa/Lagos`; default `UTC`, so agents on hosts in different zones agree |
| `targets.<name>.slot` | The physical replication slot WAL capture streams from (Postgres); default `pentym_` and the target name with `-` turned into `_`. pentym creates it if it does not exist, and never drops a slot that still holds WAL |
| `instance_provider` | Side-instance providers to try, in order: `docker`, `local`; default `[docker, local]` |
| `work_dir` | Directory for side-instance files and temporary credential files; must be absolute; default `pentym/work` in the user's cache directory |
| `tools.postgres`, `tools.mongodb` | Directories of database binaries, searched before PATH; must be absolute |
| `agent.write_only` | Refuse to run the agent with a key slot that can read backups; default `true` ([PTM-4007](../errors/PTM-4007.md)) |
| `agent.socket` | The agent's control socket: an absolute path, or a Windows named pipe; default `<work_dir>/agent.sock`, and `\\.\pipe\pentym-agent` on Windows |
| `agent.health_listen` | `host:port` for the opt-in TCP health port, which serves only `/health`, `/ready` and `/metrics`; off when empty. It always names an address, such as `127.0.0.1` or the pod IP |
| `agent.debug.pprof` | Serve Go's profiling endpoints on the control socket; default `false` |
| `retention.pitr_window` | How far back point-in-time recovery must reach, such as `7d`, `36h` or `1d12h`; default `7d`. `pentym status` shows it beside the window actually covered |
| `retention.snapshots.keep_last`, `.keep_daily`, `.keep_weekly`, `.keep_monthly`, `.keep_yearly` | How many snapshots [`pentym prune`](commands.md#pentym-prune) keeps by each rule; defaults `3`, `7`, `4`, `6` and `0`; `0` turns a rule off. See [Retention](#retention) |
| `retention.snapshots.keep_within` | Also keep every snapshot that ended within this long of the newest one, such as `30d`; off by default |
| `retention.events` | How long destructive events are kept; default `90d`, and never less than the log they point to |
| `retention.journal` | How long journal entries are kept before prune summarises them by month; default `365d` |
| `notify.redact_object_names` | Hide table, database and collection names in alerts; default `false`. See [Notifications](#notifications) |
| `notify.channels.<name>.type` | `slack` (incoming webhook), `webhook` (signed JSON) or `heartbeat` (a GET after each successful job) |
| `notify.channels.<name>.url` | A [secret reference](#secrets) to the channel's URL; it must use https, except on the loopback interface |
| `notify.channels.<name>.secret` | A [secret reference](#secrets) to the key `webhook` payloads are signed with; optional |
| `notify.channels.<name>.jobs`, `.targets` | For a `heartbeat` channel: the jobs it pings for (`backup`, `verify`, `prune`, `check`; default `backup`) and the targets (default all) |
| `notify.routes[].channels`, `.targets`, `.events`, `.min_severity` | Which alerts go to which channels; see [Notifications](#notifications) |
| `log.file` | An absolute path where the agent also writes its log, as JSON lines; off when empty. See [Logs](logging.md#log-file) |
| `log.max_size_mb`, `log.max_files` | When `log.file` is rotated, in MiB, and how many old files are kept; defaults `50` and `5` |
| `catch_up.auto` | Let `pentym status` run catch-up itself for a target whose capture lease has expired; default `false`, when status prints the `pentym catch-up` command instead |

A target name is lowercase letters, digits, `-` and `_`, starts with a letter or digit, and is at most 63 characters. Two names that differ only in `-` and `_` are not allowed, because environment overrides cannot tell them apart.

```yaml
targets:
  prod-pg:
    engine: postgres
    host: db.internal
    port: 5432
    sslmode: verify-full
    sslrootcert: /etc/pentym/db-ca.pem
    credentials:
      backup:
        user: pentym_backup
        password: env:PG_BACKUP_PW
  prod-mg:
    engine: mongodb
    uri: mongodb://db1:27017,db2:27017,db3:27017/?replicaSet=rs0&tls=true
    credentials:
      backup:
        user: pentym_backup
        password: env:MG_BACKUP_PW
```

## Repository

```yaml
repository:
  path: /var/lib/pentym/repo
  key: env:PENTYM_KEY
```

- `path` is where `pentym init` creates the repository and where every other command finds it.

A repository can be in an S3-compatible bucket instead: AWS S3, MinIO, Cloudflare R2, Backblaze B2, Wasabi or DigitalOcean Spaces.

```yaml
repository:
  s3:
    bucket: acme-pentym
    prefix: prod
    region: eu-west-1
    endpoint: https://minio.internal:9000   # S3-compatible services only
    path_style: true                        # if the service needs it
    credentials:                            # or leave out for the default chain
      access_key_id: env:PENTYM_S3_KEY_ID
      secret_access_key: env:PENTYM_S3_SECRET
  key: env:PENTYM_KEY
```

- Without `credentials`, pentym uses the AWS default credential chain: the `AWS_*` environment variables, the shared configuration and credentials files, then instance roles, IRSA or OIDC web identity. These need no secret in the config.
- pentym needs the bucket to support conditional writes (`If-None-Match: *` on `PUT`). `pentym init` tests this and records the result in the repository; on storage without it, locks and capture leases use a weaker fallback ([PTM-3005](../errors/PTM-3005.md)).
- Objects up to 16 MiB are sent in one request, larger ones in 16 MiB parts. Requests are retried on throttling, server errors and network errors, including a connection that stays silent for 2 minutes, with backoff from 1 second to 5 minutes, and at most 16 run at once.
- **Egress costs.** Restores, verification and `pentym check --full` read data back from the bucket, which most providers charge for (egress). Prices differ widely: Cloudflare R2 charges nothing for egress, and AWS S3 charges per GB read out of the region. Account for verification reads when choosing a provider.
- Commands that unlock the repository (such as `pentym key add`) ask for the passphrase in a terminal. Without a terminal (scripts, cron, CI) they read `key` instead; without either they stop with [PTM-4004](../errors/PTM-4004.md).
- A `key` value that starts with `AGE-SECRET-KEY-` is used as an age identity; anything else as a passphrase or paper recovery code. pentym tries it against every slot of that kind; `--slot <id>` limits it to one.

## Side instances

Restores and verification run a temporary database server of the backup's version, a side instance (PRD 7.6).

```yaml
instance_provider: [docker, local]
work_dir: /var/lib/pentym/work
tools:
  postgres: [/usr/lib/postgresql/17/bin, /usr/lib/postgresql/16/bin]
  mongodb: [/opt/mongodb-8.0/bin]
```

- **`docker`** runs the official `postgres:<major>` or `mongo:<version>` image through the `docker` command, with the data directory mounted. On Linux the container runs as pentym's user, so the data files stay pentym's.
- **`local`** runs `postgres` or `mongod` from the first directory in `tools.<engine>`, or on PATH, whose version matches the backup. List several directories to keep several versions.
- Providers are tried in `instance_provider` order; when none can start the version needed, the error says why for each ([PTM-6001](../errors/PTM-6001.md)).
- A side instance listens on `127.0.0.1` only, on a random port, and its superuser password is random, passed through files that only pentym's user can read or through a pipe, never on a command line, and never shown.
- `work_dir` holds each running instance's files under `instances/`, and temporary credential files under `secrets/`. Before starting an instance, pentym removes what a crashed run on the same machine left behind: servers, containers (labelled `pentym.owner-pid` and `pentym.owner-host`) and credential files.
- `pentym doctor` reports what each provider can start.

## Agent

```yaml
agent:
  write_only: true               # the default
  health_listen: 127.0.0.1:9187  # opt-in; off by default
```

- `pentym agent` unlocks the repository with `repository.key`, which should be an agent slot (`pentym key add --agent`). An agent slot can write backups and logs but never read them, so a compromised database host cannot read the backup history. With `write_only: true` the agent refuses a slot that can read.
- The control socket is local only: a Unix socket readable only by the agent's user, or a named pipe for the agent's user and Administrators. It is never exposed to the network. The CLI finds it through the same configuration.
- The TCP health port is for probes and Prometheus; no control action is ever reachable over the network.

## Schedules

```yaml
targets:
  prod-pg:
    engine: postgres
    schedule:
      backup: "daily 02:00"
      verify: "weekly sun 04:00"   # needs a full key slot: see below
      prune:  "after backup"
    timezone: Africa/Lagos
```

Each job takes one of these forms:

| Form | Runs |
| --- | --- |
| `daily HH:MM` | Every day at that local time |
| `weekly <day> HH:MM` | Once a week; `<day>` is `mon` … `sun` |
| `every <duration>` | At multiples of the duration, such as `every 6h` (00:00, 06:00, …, UTC) or `every 30m`; at least `1m`, whole minutes, days as `1d` |
| `after <job>` | Each time that job succeeds; never after a failed run |
| 5-field cron | Minute, hour, day of month, month, day of week, such as `0 */4 * * *` |

- **Only the lease holder runs schedules**, so with a standby agent each run happens once. Each run is recorded in the repository (`targets/<id>/schedule/`) when it starts and when it ends. A new holder picks up from there: it never repeats a finished run, and runs again one that its predecessor did not finish, if that is still within the grace window.
- **Jitter:** runs start a fixed offset after their slot, the same for every run of a target but different between targets: below the smaller of 5 minutes and 10% of the interval. `pentym status --live` shows the next run time with it.
- **No overlap:** a run due while the previous run of the same job is still going is skipped and journaled.
- **Missed runs:** after downtime, the newest missed run starts once if it is within the grace window (the smaller of 6 hours and half the interval); older ones are never replayed, and a run missed by more is skipped, journaled, and waits for the next slot.
- **One heavy job at a time** per agent: scheduled jobs, and base backups capture forces after a gap, wait for each other.
- **Daylight saving:** times of day follow the local clock. A time skipped when clocks go forward runs that much later (02:30 runs at 03:30); a time that happens twice when clocks go back runs once.
- **Dead-man's switch:** with a timed backup schedule, a target whose newest snapshot is older than 1.5× the interval, and at least the interval plus 1 hour, is reported as overdue ([PTM-8002](../errors/PTM-8002.md)), by the agent and by `pentym status`. Status reads only the repository, so this also covers backups run from cron.
- Every run and every skip is journaled as `scheduled-<job>`, beside the job's own entry.
- **Verify, prune and check read backups.** An agent with an agent key slot cannot, so it refuses to start with them in its schedule ([PTM-8003](../errors/PTM-8003.md)); run them from cron or CI with a full slot instead (`pentym prune --yes` for prune), or give the agent a full slot with `agent.write_only: false`. Scheduled verify runs the `standard` preset; scheduled check reads a 5% sample of the target's data; scheduled prune applies the retention policy to the whole repository without asking, so schedule it on one target only.

## Retention

```yaml
retention:
  pitr_window: 7d
  snapshots:
    keep_last: 3
    keep_daily: 7
    keep_weekly: 4
    keep_monthly: 6
    keep_yearly: 0
    keep_within: 30d   # optional
  events: 90d
  journal: 365d
```

[`pentym prune`](commands.md#pentym-prune) applies these to every target in the repository. A snapshot is kept if any rule keeps it:

- `keep_last` keeps the newest snapshots; `keep_daily`, `keep_weekly`, `keep_monthly` and `keep_yearly` keep the newest snapshot of each of that many recent days, ISO weeks, months and years that have one, counted in the target's `timezone`; `keep_within` keeps every snapshot that ended within that long of the newest one.
- Always kept, whatever the counts: pinned snapshots (`pentym pin`), the target's newest snapshot, its newest verified one, and its **anchor**: the newest snapshot that ended before the PITR window starts. Log segments that end before the anchor's start are deleted, so point-in-time recovery always reaches back the whole window.
- If a target's last 3 backups failed, none of its snapshots is deleted ([PTM-3006](../errors/PTM-3006.md)).
- Prune also deletes checkpoints, heartbeats and schedule records older than the PITR window (keeping the newest of each), the pins and verify results of deleted snapshots, catalog snapshots older than the anchor (keeping the newest before it), and events older than both `events` and the anchor. Journal months older than `journal` are replaced by a monthly summary.

## Notifications

```yaml
notify:
  redact_object_names: false
  channels:
    team-slack:
      type: slack
      url: env:SLACK_WEBHOOK_URL
    ops-hook:
      type: webhook
      url: env:OPS_HOOK_URL
      secret: env:OPS_HOOK_SECRET
    hc-backup:
      type: heartbeat
      url: env:HC_PING_URL
      jobs: [backup]          # default
      targets: [prod-pg]      # default: all
  routes:
    - channels: [team-slack]  # warning and above, everything
    - channels: [ops-hook]
      targets: [prod-pg]
      events: [destructive_event, verify_failed]
      min_severity: info
```

A route sends each alert that matches its `targets`, `events` and `min_severity` (`info`, `warning` or `critical`; default `warning`) to its channels; an alert matching several routes reaches each channel once. Without any route, every `slack` and `webhook` channel gets every alert of warning severity and above, so the info alerts are off by default. A `heartbeat` channel takes no alerts: pentym GETs its URL after each successful run of its jobs, so a monitor such as healthchecks.io, Uptime Kuma or Better Stack alerts when the pings stop.

| Event | Severity | Raised by |
| --- | --- | --- |
| `destructive_event` | critical | The agent, when capture detects a DROP, TRUNCATE, dropDatabase or bulk delete; the alert names the `pentym restore … --before-event` command |
| `verify_failed` | critical | `pentym verify` and scheduled verify ([PTM-7005](../errors/PTM-7005.md)) |
| `capture_gap` | critical | The agent, when WAL or oplog entries were lost ([PTM-5001](../errors/PTM-5001.md)) |
| `backup_overdue` | critical | The agent's scheduler and `pentym status`: the dead-man's switch ([PTM-8002](../errors/PTM-8002.md)) |
| `check_failed` | critical | `pentym check` and scheduled check, when they find corruption |
| `slot_retention`, `capture_lag` | warning or critical | The agent's monitoring, at the thresholds of PRD 9.1 |
| `oplog_window` | warning or critical | The agent, when the MongoDB oplog window runs short |
| `backup_failed` | warning | `pentym backup`, scheduled and forced backups |
| `agent_failover` | warning | An agent that takes over a capture lease its holder stopped renewing |
| `prune_refused` | warning | `pentym prune`, when a target's last backups failed ([PTM-3006](../errors/PTM-3006.md)) |
| `one_key_slot` | warning | The agent at start and `pentym status`, when the repository has a single full key slot ([PTM-4006](../errors/PTM-4006.md)) |
| `backup_succeeded`, `verify_passed`, `prune_summary` | info | The same commands, when they succeed |

Every alert says what happened, the target, the time, why it matters and the next command to run, and carries metadata only, never row data.

- **Anti-fatigue.** Capture lag, retained WAL and the oplog window must hold for 2 minutes before they alert, and stay clear for 5 minutes before a resolved message; a reading that comes back within those 5 minutes sends nothing new. A worse level alerts again at once. Other states (the dead-man's switch, a single key slot) alert and resolve at once. One-off events alert at once; repeats of the same event within an hour are grouped into one alert with a count. Each destructive event is its own alert.
- **Delivery.** Alerts go through an outbox under `work_dir/notify`, shared by the agent and every command on the machine, and are delivered with retries (1 s, doubling up to 5 min, given up after 24 hours, [PTM-9001](../errors/PTM-9001.md)). A command spends at most 10 seconds delivering before it exits; what is left is delivered by the agent or the next command. Delivery never blocks or fails the work, and each attempt is journaled as `notify`.
- **Webhook payload.** A `POST` of JSON with `"schema": "pentym.alert/v1"`, `id` (the same for retries of one message), `kind` (`alert`, `resolved` or `test`), `event`, `severity`, `target`, `message_id`, `fact`, `impact`, `next`, `time`, `since`, `repeats`, `host`, `text` (the alert as pentym prints it) and `pentym_version`. Fields are only added within a schema version.
- **Signature.** With `secret` set, each request carries `X-Pentym-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">`. Recompute it with the secret, compare in constant time, and reject timestamps more than a few minutes old, so a captured request cannot be replayed.
- **Privacy.** URLs and signing keys are secret references and never appear in alerts, logs or the journal; `redact_object_names: true` replaces table, database and collection names with `[redacted]`.

## Includes

```yaml
include:
  - common.yaml
  - targets/prod.yaml
```

- Paths are relative to the file that includes them.
- Included files are applied first, in order, then the including file on top.
- Mappings merge key by key; single values and lists are replaced.
- A file that includes itself, directly or through others, is an error.

## Environment overrides

Any key that holds a single value can be set with an environment variable: `PENTYM_` followed by the key path, with `__` (two underscores) between levels.

```sh
PENTYM_ALLOW_PLAINTEXT_SECRETS=false
PENTYM_TARGETS__PROD_PG__ENGINE=postgres
```

- Names match keys regardless of case, and `_` matches `-`, so `PROD_PG` matches the target `prod-pg`.
- A target must already exist in the file to be overridden.
- A variable whose first part matches no top-level key is not an override and is ignored, so secrets read through `env:` can be named `PENTYM_…` too, such as `PENTYM_AGENT_KEY`; a misspelt top-level key is ignored the same way. Below a matching key, a part that matches nothing, or matches two entries, is an error.
- `PENTYM_CONFIG` and variables starting `PENTYM_TEST_` are not overrides.

## Secrets

The config holds secrets only as references, resolved each time a secret is used, so a rotated secret takes effect on the next connection without a restart.

| Reference | Reads the secret from |
| --- | --- |
| `env:NAME` | The environment variable `NAME`; an unset or empty variable is an error |
| `file:/path` | A file, such as a Docker or Kubernetes secret mount; one trailing newline is ignored |
| `keychain:service/item` | macOS Keychain, Windows Credential Manager or Linux Secret Service |
| `cmd:<helper>` | The standard output of a helper such as `op read op://vault/db/password`; one trailing newline is ignored |

A `cmd:` helper:

- runs directly, without a shell; quote arguments that contain spaces with `'…'` or `"…"`;
- must finish within 30 seconds;
- inherits pentym's environment and gets empty standard input;
- is shown, with its arguments, in messages and the journal, so its arguments must never contain a secret.

A value written in the file is rejected ([PTM-1001](../errors/PTM-1001.md)) unless `allow_plaintext_secrets: true` is set and only the file's owner can read it ([PTM-1002](../errors/PTM-1002.md)). An environment override of a secret must always be a reference.

pentym never prints a secret: logs, errors, `--json` output, journal entries and notifications show `[redacted]`, or the reference itself, such as `env:PGPASSWORD`.

## Limitations

- Go's garbage collector cannot guarantee that a secret is wiped from memory; pentym clears the buffers it controls.
- The `keychain:` reference needs a keychain for the user pentym runs as; servers often have none, so use `env:` or `file:` there.
- On Windows, the check for files other users can read looks at Everyone, Users and Authenticated Users only.
