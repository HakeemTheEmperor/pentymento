# Benchmarks

Pentymento's published numbers come from here, and `make bench` reproduces them: the scripts, the datasets' generators, every tool's configuration and the raw results are in this directory. No number appears in the README or the docs before it is measured; a test fails if README's "By the numbers" differs from what [`results/`](results/README.md) gives.

## What is measured

The five headline metrics of PRD 10.3, for Postgres and MongoDB, for pentym, a baseline and reference tools.

| # | Metric | How |
| --- | --- | --- |
| 1 | Peak memory of one backup, at 10, 50 and 100 GB | One backup into an empty repository, on a static dataset. Peak memory is the command's maximum resident set (`getrusage`), its child processes included; for PBM, whose work happens in `pbm-agent`, the agent's resident set sampled every 200 ms. Time and CPU are recorded too |
| 2 | Storage after 30 days of daily backups, against 30 dumps | A 10 GB dataset; each day changes 2% to 5% of the rows or documents (a seeded share, the same rows every run) and every tool takes its daily backup. Then the bytes under each tool's prefix in the bucket. pgBackRest and WAL-G need WAL archiving for consistent backups, so their totals include it; their backups alone are reported too |
| 3 | Time to undo a drop, against a full restore | Every tool protects the dataset, a load runs for 2 minutes, then `DROP TABLE pgbench_accounts` (the largest table) or the `usertable` collection, and writes go on elsewhere for 2 minutes. Then each tool brings the data back, timed from the command's start until the table can be queried: pentym with `restore --before-event`, which keeps the later writes; the baseline by restoring its last dump into a new database; pgBackRest and WAL-G by point-in-time recovery into a new data directory, timed until the table can be queried there, without copying it back into the live database as pentym and the baseline do; PBM by point-in-time restore in place. Once every tool can restore to before the drop, pgBackRest's and WAL-G's WAL archiving is turned off, so it does not compete with the undos |
| 4 | Database overhead | Throughput and p50 and p99 latency of `pgbench` (TPC-B-like, 16 clients) or a YCSB workload A (half reads, half updates, 16 clients), for 5 minutes, at 50 GB: with nothing running; with pentym's agent capturing; capturing while base backups run back to back, unthrottled and at `max_rate: 50MB/s`; and while each other tool's backups run back to back |
| 5 | Capture lag | pentym's agent capturing while a fixed-rate write load runs, at 500, 2,000 and 8,000 transactions or updates per second. Every second, the age of the newest change stored in the bucket: what a crash at that moment would lose. Postgres: the server's flushed WAL position is noted every second; the newest stored segment's key gives how far the stored WAL reaches, and the lag is the time since the server reached that position, between notes in proportion to the WAL written. MongoDB: the newest oplog entry's time against the newest stored batch's last entry, read from its key. The walsender's `flush_lag` is not used: pentym confirms WAL just after storing it, so `flush_lag` shows the upload's time, not how long a change waits to be safe |

`make bench` runs each measurement 3 times by default (`--runs`); the summary gives the median, with the minimum and maximum beside it. The results published for v1 are one run of each (PRD decision 22): see their `notes.md`.

**Datasets.** Postgres: `pgbench -i` at the scale for about 10, 50 or 100 GB (the measured size is recorded). MongoDB: a seeded YCSB-style `usertable` of documents with ten 100-byte fields. Churn and documents come from fixed seeds, so every run sees the same data.

**Tools.**

| Tool | Version | Configuration |
| --- | --- | --- |
| pentym | the commit under test | [configs/pentym.yaml.tmpl](configs/pentym.yaml.tmpl): the minimal roles from `pentym init --print-sql` and `--print-mongo`, an agent key slot, `fast_checkpoint: true` as pgBackRest's `start-fast` and WAL-G, side instances from the server's own binaries |
| Baseline | `pg_dump` 17 / `mongodump` | `pg_dump \| gzip \| upload` or `mongodump --archive \| gzip \| upload`, as a cron job would run them; the upload streams in 16 MiB parts and is measured with the rest |
| pgBackRest | 2.60 (PGDG) | [configs/pgbackrest.conf.tmpl](configs/pgbackrest.conf.tmpl): block incremental with bundling, zstd, asynchronous archiving, 4 processes; full first, then incremental |
| WAL-G | 3.0.10 | [configs/walg.env.tmpl](configs/walg.env.tmpl): zstd, delta backups up to 6 steps, 4 upload workers |
| Percona Backup for MongoDB | 2.17 | [configs/pbm.yaml.tmpl](configs/pbm.yaml.tmpl): logical backups and point-in-time recovery, zstd |

The reference tools are configured as their documentation recommends for this kind of deployment. If you know a better configuration for any of them, open an issue or a pull request against its file: we will rerun and publish the change.

## The machine

| | |
| --- | --- |
| Instance | AWS `i4i.2xlarge`: 8 vCPU, 64 GB, 1 × 1,875 GB local NVMe |
| OS | Ubuntu 24.04 LTS |
| Storage | One S3 bucket in the instance's region; credentials from the instance role |
| Servers | Postgres 17 (PGDG) with [configs/postgresql.conf](configs/postgresql.conf), and MongoDB 8.0 as a one-member replica set with [configs/mongod.conf](configs/mongod.conf), both on the NVMe disk |

Each run records the actual hardware and every version in `environment.json` beside its results.

## Running it

1. Create an S3 bucket in a region, with no versioning and no lifecycle rules, and an IAM role for EC2 that allows `s3:ListBucket`, `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject` and `s3:AbortMultipartUpload` on it.
2. Launch an `i4i.2xlarge` with Ubuntu 24.04 in that region, with the role.
3. On it:

   ```sh
   git clone https://github.com/HakeemTheEmperor/pentymento && cd pentymento
   sudo BENCH_NVME=/dev/nvme0n1 bash bench/bootstrap.sh   # the ~1.7T disk lsblk shows
   cp bench/bench.env.example bench/bench.env   # set BENCH_S3_BUCKET and BENCH_S3_REGION
   sudo make bench-setup
   sudo make bench SCALE=small BENCH_OUT=/tmp/check   # minutes: checks every scenario
   sudo make bench                                     # the full run
   ```

   `lsblk` shows the instance-store device, about 1.7T with no partitions; its name changes between instances, and it is erased, so never name the root disk. [Run the benchmarks on AWS](../docs/benchmark-on-aws.md) gives every step, from launching the instance. The full run takes about a day; run it in `tmux` or `screen`. `BENCHARGS="--metrics 2 --engines postgres"` runs part of it.
4. Copy the results directory (`bench/results/<date>-full`) back, run `make bench-report`, and commit the directory, its `summary.md` and the README.

Or register the instance as a GitHub self-hosted runner with the label `pentym-bench`, after steps 1 to 3's bootstrap and `bench/bench.env`, and start the `bench` workflow with `where: machine`: it runs the same commands and uploads the results directory as an artifact.

To check the harness without AWS, on any Ubuntu 24.04 with Docker, `sudo bash bench/smoke.sh` starts a local MinIO over TLS and writes `bench/bench.env` for it; then `sudo make bench-setup bench SCALE=small`. The `bench` workflow does exactly this every night on GitHub's runner and on every pull request that changes the harness, and fails if any scenario fails. Run it before paying for the benchmark machine. Every wait in a run logs what it waits for and, each minute, what still stands in the way.

## Results

[results/](results/README.md) holds every published run: `environment.json` (the machine and versions), `raw.jsonl` (one line per measurement, every run, failures included), `summary.md` (every tool, with ranges) and `logs/`.

## Microbenchmarks

`make bench-micro` runs Go microbenchmarks of the chunker, chunk IDs, compression, chunk encryption, key wrapping and pack encoding. CI runs them on every pull request for the base and the head and compares them with `benchstat`; a time regression over 10% is flagged.

## Limitations

- One machine type, one region, one run of the harness at a time. Other hardware, network distances to the bucket and storage providers will give other numbers.
- Postgres and MongoDB run on the same machine as the tools, so tools and databases compete for CPU, memory and disk, as they do in the all-on-one-host setup.
- pgbench's TPC-B-like workload and YCSB workload A are synthetic; your write rate and row sizes decide what you see.
- Peak memory through `getrusage` counts the largest single process among a command and its children, not their sum.
- PBM runs logical backups: MongoDB Community has no hot physical backup.
- Capture lag on MongoDB has a resolution of one second, from oplog timestamps. On Postgres it assumes WAL is written at an even pace within each second, as the fixed-rate load writes it.
- Undo times include starting the side instance or the restored server, but not the time to notice the drop.
- Undo times do not end at the same point: pentym's and the baseline's end with the table back in the live database, pgBackRest's and WAL-G's with it readable in a separate restored server, before any copy back.
- Metric 4's conditions run one after another on the same dataset, with nothing running first, and no `VACUUM` between them, so later conditions run on a slightly more bloated table.
- MongoDB's fixed-rate load is 16 clients, each paced by a ticker: an update slower than its interval skips a tick, so the higher rates may not be reached. The results give the rate achieved.
