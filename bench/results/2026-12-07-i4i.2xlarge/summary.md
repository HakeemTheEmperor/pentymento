# Benchmark results, 2026-12-04

Measured with `make bench` (bench/README.md): one run of each measurement.

How this run was put together, and what to know reading it: [notes.md](notes.md).

| Machine | |
| --- | --- |
| Instance | i4i.2xlarge, us-east-1 |
| CPU | Intel(R) Xeon(R) Platinum 8375C CPU @ 2.90GHz, 8 vCPU |
| Memory | 66.3 GB |
| Data disk | Amazon EC2 NVMe Instance Storage  1.7T |
| Storage | S3, us-east-1 |
| Kernel | 7.0.0-1018-aws (first machine), 7.0.0-1021-aws (second) |
| mongod | db version v8.0.38 |
| mongodump | mongodump version: 100.20.1 |
| pbm | 2.17.0 |
| pentym | pentym dev (commits 4ba2740 and cdadd66, go1.26.11, linux/amd64; pentym's code is the same in both) |
| pgbackrest | pgBackRest 2.60.1 |
| postgres | postgres (PostgreSQL) 17.12 (Ubuntu 17.12-1.pgdg24.04+1) |
| wal-g | wal-g version v3.0.10	c4f30d4	2026.11.17_20:44:42	PostgreSQL |

## 1. Peak memory of one backup

| Engine | Tool | Dataset | Database | Peak memory | Time | CPU | Failures |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Postgres | pentym | 10 GB | 9.8 GB | 559 MiB | 17 s | 46 s | |
| Postgres | dump + gzip + upload | 10 GB | 9.8 GB | 39 MiB | 30 s | 34 s | |
| Postgres | pgBackRest | 10 GB | 9.8 GB | 43 MiB | 9.7 s | 24 s | |
| Postgres | WAL-G | 10 GB | 9.8 GB | 185 MiB | 15 s | 25 s | |
| Postgres | pentym | 50 GB | 49.2 GB | 591 MiB | 1m 21s | 3m 49s | |
| Postgres | dump + gzip + upload | 50 GB | 49.2 GB | 70 MiB | 2m 31s | 2m 54s | |
| Postgres | pgBackRest | 50 GB | 49.2 GB | 70 MiB | 41 s | 1m 57s | |
| Postgres | WAL-G | 50 GB | 49.2 GB | 234 MiB | 1m 17s | 2m 15s | |
| Postgres | pentym | 100 GB | 98.4 GB | 570 MiB | 2m 42s | 7m 40s | |
| Postgres | dump + gzip + upload | 100 GB | 98.4 GB | 70 MiB | 5m 02s | 5m 47s | |
| Postgres | pgBackRest | 100 GB | 98.4 GB | 70 MiB | 1m 28s | 3m 54s | |
| Postgres | WAL-G | 100 GB | 98.4 GB | 232 MiB | 2m 30s | 4m 28s | |
| MongoDB | pentym | 10 GB | 10.5 GB | 596 MiB | 1m 22s | 2m 37s | |
| MongoDB | dump + gzip + upload | 10 GB | 10.5 GB | 220 MiB | 8m 05s | 7m 06s | |
| MongoDB | Percona Backup for MongoDB | 10 GB | 10.5 GB | 309 MiB | 1m 35s | 0.1 s | |
| MongoDB | pentym | 50 GB | 52.7 GB | 593 MiB | 6m 54s | 12m 59s | |
| MongoDB | dump + gzip + upload | 50 GB | 52.7 GB | 225 MiB | 42m 08s | 35m 40s | |
| MongoDB | Percona Backup for MongoDB | 50 GB | 52.7 GB | 319 MiB | 7m 55s | 0.5 s | |
| MongoDB | pentym | 100 GB | 105.4 GB | 621 MiB | 13m 44s | 25m 55s | |
| MongoDB | dump + gzip + upload | 100 GB | 105.4 GB | 225 MiB | 1h 25m | 1h 11m | |
| MongoDB | Percona Backup for MongoDB | 100 GB | 105.4 GB | 366 MiB | 19m 19s | 1.2 s | |

## 2. Storage after daily backups

| Engine | Tool | Database | Days | Stored | Backups alone | Failures |
| --- | --- | --- | --- | --- | --- | --- |
| Postgres | pentym | 9.8 GB | 30 | 45.5 GB | — | |
| Postgres | dump + gzip + upload | 9.8 GB | 30 | 23.6 GB | — | |
| Postgres | pgBackRest | 9.8 GB | 30 | 132.6 GB | 43.6 GB | |
| Postgres | WAL-G | 9.8 GB | 30 | 129.6 GB | 40.6 GB | |
| MongoDB | pentym | 10.5 GB | 30 | 207.7 GB | — | |
| MongoDB | dump + gzip + upload | 10.5 GB | 30 | 212.7 GB | — | |
| MongoDB | Percona Backup for MongoDB | 10.5 GB | 30 | 208.7 GB | — | |

## 3. Time to undo a drop

| Engine | Tool | Dataset | Time | Failures |
| --- | --- | --- | --- | --- |
| Postgres | pentym | 10 GB | 3m 28s | |
| Postgres | dump + gzip + upload | 10 GB | 1m 13s | |
| Postgres | pgBackRest | 10 GB | 1m 32s | |
| Postgres | WAL-G | 10 GB | 52 s | |
| Postgres | pentym | 50 GB | 12m 14s | |
| Postgres | dump + gzip + upload | 50 GB | 7m 19s | |
| Postgres | pgBackRest | 50 GB | 3m 13s | |
| Postgres | WAL-G | 50 GB | 1m 59s | |
| Postgres | pentym | 100 GB | 21m 42s | |
| Postgres | dump + gzip + upload | 100 GB | 14m 11s | |
| Postgres | pgBackRest | 100 GB | — | 1 failed: pgbackrest: exit status 61: 2026-12-07 15:42:47.512 P00  ERROR: [061]: unable to remove path '/var/spool/pgbackrest/archive/bench': [39] Directory not empty |
| Postgres | WAL-G | 100 GB | 2m 59s | |
| MongoDB | pentym | 10 GB | 8m 07s | |
| MongoDB | dump + gzip + upload | 10 GB | 3m 08s | |
| MongoDB | Percona Backup for MongoDB | 10 GB | 16m 35s | |
| MongoDB | pentym | 50 GB | 35m 34s | |
| MongoDB | dump + gzip + upload | 50 GB | 15m 39s | |
| MongoDB | Percona Backup for MongoDB | 50 GB | 25m 31s | |
| MongoDB | pentym | 100 GB | 1h 10m | |
| MongoDB | dump + gzip + upload | 100 GB | 31m 21s | |
| MongoDB | Percona Backup for MongoDB | 100 GB | 35m 39s | |

## 4. Database overhead

| Engine | Tool | Condition | Throughput | p50 latency | p99 latency | Failures |
| --- | --- | --- | --- | --- | --- | --- |
| Postgres | — | off | 15122/s | 1.0 ms | 1.9 ms | |
| Postgres | — | off (second machine) | 15193/s | 1.0 ms | 2.0 ms | |
| Postgres | pentym | capturing | 13674/s | 1.1 ms | 2.4 ms | |
| Postgres | pentym | capturing + backup | 10261/s | 1.5 ms | 4.4 ms | |
| Postgres | pentym | capturing + backup at 50MB/s | 12861/s | 1.1 ms | 3.4 ms | |
| Postgres | dump + gzip + upload | backup | 7185/s | 2.0 ms | 5.4 ms | |
| Postgres | pgBackRest | backup (second machine) | 9467/s | 1.4 ms | 5.6 ms | |
| Postgres | WAL-G | backup (second machine) | 10432/s | 1.4 ms | 4.6 ms | |
| MongoDB | — | off | 10748/s | 1.2 ms | 6.1 ms | |
| MongoDB | — | off (second machine) | 8956/s | 1.3 ms | 8.9 ms | |
| MongoDB | pentym | capturing | 10747/s | 1.2 ms | 6.2 ms | |
| MongoDB | pentym | capturing + backup | 8706/s | 1.3 ms | 8.9 ms | |
| MongoDB | pentym | capturing + backup at 50MB/s | 8810/s | 1.3 ms | 8.9 ms | |
| MongoDB | dump + gzip + upload | backup | 9788/s | 1.3 ms | 8.2 ms | |
| MongoDB | Percona Backup for MongoDB | backup (second machine) | 6984/s | 1.5 ms | 12.7 ms | |

## 5. Capture lag

| Engine | Rate | Achieved | p50 lag | p99 lag | Failures |
| --- | --- | --- | --- | --- | --- |
| Postgres | 500/s | 503/s | 1.1 s | 2.3 s | |
| Postgres | 2000/s | 1995/s | 0.4 s | 0.8 s | |
| Postgres | 8000/s | 7999/s | 13 s | 17 s | |
| MongoDB | 500/s | 500/s | 5.0 s | 11 s | |
| MongoDB | 2000/s | 1839/s | 3.0 s | 8.0 s | |
| MongoDB | 8000/s | 4833/s | 2.0 s | 8.0 s | |
