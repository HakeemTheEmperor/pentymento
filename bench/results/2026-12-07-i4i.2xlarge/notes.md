# How this run was put together

These results come from five runs of `make bench` with `--runs 1`, on two i4i.2xlarge machines in us-east-1, between 4 and 7 December 2026. pentym's code is the same in all five; only the benchmark harness changed between them.

| Measurements | Machine | Started |
| --- | --- | --- |
| MongoDB: peak memory and undo time (metrics 1 and 3) | first | 2026-12-04 |
| Postgres and MongoDB: storage, and overhead for pentym and the baseline (metrics 2 and 4) | first | 2026-12-05 |
| Postgres: peak memory and undo time (metrics 1 and 3) | second | 2026-12-07 |
| Postgres and MongoDB: overhead for pgBackRest, WAL-G and PBM (metric 4) | second | 2026-12-07 |
| Postgres and MongoDB: capture lag (metric 5) | second | 2026-12-07 |

`environment.json` describes the first machine; the second differs only in its kernel.

**Overhead on the second machine.** In the first machine's overhead run, the baseline's cancelled upload kept running through pgBackRest's, WAL-G's and PBM's measurements, a harness fault since fixed. Those three were measured again on the second machine and the first run's figures left out. Throughput differs between machines, MongoDB's by 17% with nothing running, so the second machine has its own measurement with nothing running, labelled `off (second machine)`: compare each `(second machine)` row with it, not with `off`.

**pgBackRest's undo at 100 GB failed.** pgBackRest's restore deletes the stanza's spool path before it starts, and the harness restored beside the live server, whose asynchronous archiving wrote to the same path; a file arrived during the deletion. This is a fault in the harness, not in pgBackRest, and it is now fixed: the restore has a spool path of its own.

**Postgres undo times ran with WAL archiving on.** pgBackRest's and WAL-G's archiving stayed on while every tool's undo was timed. pentym's and the baseline's undos write the table back into the live server, so that WAL was compressed and uploaded alongside the undos that followed. The harness now turns archiving off first. How much this slowed each undo was not measured.

The undo times do not end at the same point either: see bench/README.md's limitations.
