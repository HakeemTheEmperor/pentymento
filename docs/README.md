<p align="center"><img src="brand/logo/mark.svg" width="88" alt="The Pentymento mark: three even layers inside a counter-clockwise arrow"></p>

# Pentymento™ documentation

**Every earlier version, still underneath.**

Pentymento gives self-hosted Postgres and MongoDB point-in-time recovery and undo-DROP, in a single binary, `pentym`. Named after *pentimento*: the earlier version of a painting that still shows through the paint.

## Tutorials: learn by doing

- [Quick start](tutorials/quick-start.md): your first backup in five minutes.
- [Undo your first DROP](tutorials/undo-a-drop.md): drop a table on purpose and bring it back, writes after it untouched.

## How-to guides: solve one task

The [operations guide](how-to/README.md):

- [Choose a deployment setup](how-to/deployment-setups.md)
- [Create the minimal database roles](how-to/minimal-roles.md)
- [Keep backups in S3, R2 or another bucket](how-to/s3-and-r2.md)
- [Protect backups with S3 Object Lock](how-to/object-lock.md)
- [Run the agent on Kubernetes](how-to/kubernetes.md)
- [Verify backups and prune in GitHub Actions](how-to/github-actions.md)
- [Change passphrases and rotate keys](how-to/rotate-keys.md)
- [Troubleshooting](how-to/troubleshooting.md)

## Reference: exact facts

- [Commands](reference/commands.md): every command and flag
- [Configuration](reference/config.md): every key
- [Defaults](reference/defaults.md): every default value in one place
- [Exit codes](reference/exit-codes.md)
- [Messages](errors/README.md): every message ID, with its cause and fix
- [Metrics](reference/metrics.md) and [logs](reference/logging.md)
- [Glossary](reference/glossary.md)

## Explanation: understand why

- [Architecture](architecture.md): one binary, two modes, and why restores never need the agent
- [Event detection](event-detection.md): how a `DROP TABLE` is found in WAL that holds no SQL
- [Crypto design and threat model](crypto.md): write-only agents, key slots, what is and is not hidden
- [Repository format](repository-format.md): every object pentym stores, specified so others can read it
- [Database tools](tools.md): how pentym runs `pg_dump`, `mongodump` and friends safely
- [Undo the DROP: the design of Pentymento 1.0](launch.md): the launch write-up, with the benchmark results and the limits

## Project

- [Design documents](design/): the product requirements, the software design, the brand guidelines and the build order
- [Run the benchmarks on AWS](benchmark-on-aws.md): the benchmark machine, step by step
- [Release Pentymento](releasing.md): what a release publishes, its one-time setup, cutting one and verifying it
- [Record the demo](demo/README.md): the two-act demo GIF, from a script
- [Brand kit](brand/README.md): the logo, colours and type
- [Contributing](../CONTRIBUTING.md), [security policy](../SECURITY.md), [trademark policy](../TRADEMARKS.md)
