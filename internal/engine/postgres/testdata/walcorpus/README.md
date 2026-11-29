# WAL corpus

Real WAL from Postgres 16, 17 and 18, each with the catalog timeline read
beside it, for `TestWALCorpus`, which decodes it on every OS without a
server.

Each version has two files:

- `pg<version>.wal`: the WAL capture received, from the page holding the
  first statement to past the last.
- `pg<version>.json`: where that WAL starts, the segment size, the catalog
  snapshots stored while it was written, and the events it must yield.

The statements (in `TestPostgresEvents`) are `VACUUM FULL`, `CLUSTER`, a
rewriting `ALTER TABLE`, `REINDEX`, `ALTER TABLE ... SET TABLESPACE` (none
reported), then `TRUNCATE`, `DROP TABLE` in the target's database and in
another, and `DROP DATABASE`.

To regenerate it, run the `walcorpus` workflow (Actions, Run workflow),
download its `walcorpus` artifact, and replace the files here. Locally,
with Docker:

```
PENTYM_TEST_POSTGRES=17 PENTYM_WRITE_WAL_CORPUS=$PWD/internal/engine/postgres/testdata/walcorpus \
  go test -tags integration -run TestPostgresEvents ./internal/engine/postgres/
```
