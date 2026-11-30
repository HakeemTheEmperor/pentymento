# Glossary

Pentymento uses exactly one name for each idea, in the docs, the CLI's output, metrics and alerts. `make lint` checks the docs and the CLI's messages for the unambiguous alternatives in the last column.

<!-- docscheck:allow-start -->
| Term | Meaning | Not called |
| --- | --- | --- |
| **Target** | One configured database: a Postgres cluster or a MongoDB replica set or standalone server | source, instance, database connection |
| **Repository** | Where Pentymento stores everything: a local directory or a bucket | vault, store, backup location |
| **Snapshot** | A base backup in the repository | full backup, dump, backup set |
| **Log segment** | One stored unit of WAL (Postgres) or one batch of oplog entries (MongoDB) | archive, log file, incremental |
| **Chunk**, **pack**, **index** | The deduplicated pieces of snapshots, grouped into packs, found through the index | block, blob |
| **Agent** | The long-running `pentym agent` process | daemon, service (except the operating-system service it runs as) |
| **Lease** | An agent's claim to capture a target | lock |
| **Heartbeat** | An agent's periodic record that it is alive | ping |
| **Checkpoint** | The last position safely stored | bookmark, cursor |
| **Event** | A detected destructive operation, such as a `DROP TABLE` | incident, alert |
| **Recovery window** | The span of time you can restore to, configured and actual | retention, restore range |
| **Gap** | A missing stretch of log segments | hole, corruption |
| **Anchor snapshot** | The snapshot just before the recovery window begins, always kept | base, root |
| **Side instance** | The temporary database server restore and verify bring a snapshot up in | scratch DB, sandbox, temp server |
| **Extract** | Copy recovered tables or collections from the side instance into production | import, merge |
| **Rewind** | Restore the whole cluster to a point (opt-in) | rollback, revert |
| **Key slot** | A way to unlock the repository's key: a full slot, or an agent slot that can write but not read | password, key file |
| **Journal** | The repository's history of operations | audit log, history file |
| **Verify** | Restore-based proof that a snapshot works, levels L0 to L5 | test, validate |
| **Catch-up** | A one-shot run that stores the WAL or oplog retained while no agent captured | sync, resync |
<!-- docscheck:allow-end -->

Words with an ordinary meaning, such as a database *lock*, a MongoDB *cursor* or the Docker *daemon*, keep it.
