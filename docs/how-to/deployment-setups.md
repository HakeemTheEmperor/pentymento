# Choose a deployment setup

Nothing has to run on the database host: replication and oplog tailing both work over the network, and restores run wherever there is disk. Pentymento supports three layouts, and `pentym init` configures whichever you pick.

| Setup | Agent runs on | Connects to the database | Best for |
| --- | --- | --- | --- |
| [All on one host](#all-on-one-host) | The database host | The Unix socket, with peer authentication: no password | One server running your app and its database |
| [Dedicated backup host](#dedicated-backup-host) | A separate machine running agents for several targets | TLS over the network | Small teams; keeping backup load off database hosts |
| [Kubernetes](#kubernetes) | A Deployment beside the database, two replicas | The database's Service | Databases already on Kubernetes |

In every setup, restores and verification can run on another machine: an admin laptop, a restore host or a CI runner with disk about the size of the database and Docker or the database's binaries. Read-only commands (`list`, `status`, `events`, `history`) need only storage access and a key slot.

## All on one host

```sh
sudo pentym init --setup same-host
```

- **Connection.** Postgres connects through the Unix socket (`host: /var/run/postgresql`) with **peer authentication**: the operating-system user `pentym` (the agent's service user) logs in as `pentym_backup` and `pentym_repl` through a `pg_ident.conf` map, so no password exists to leak. MongoDB has no peer authentication: pentym uses its socket, `/tmp/mongodb-27017.sock`, with a password from a file.
- **Throttling.** `max_rate: 50MB/s` caps how fast base backups read, so a backup leaves your application disk bandwidth. Raise it if backups take too long and the disk has room.
- **Access rules.** `pentym init --print-sql --setup same-host` ends with the lines for `pg_hba.conf` and `pg_ident.conf`:

  ```text
  local   all          pentym_backup,pentym_restore   peer map=pentym
  local   replication  pentym_backup,pentym_repl      peer map=pentym
  ```

- **If the host dies,** everything already uploaded is safe. Keep the repository off the host, in a bucket, for that to hold: a local directory on the same disk dies with it.

## Dedicated backup host

```sh
sudo pentym init --setup separate-host --allow-from 10.0.0.5
```

`10.0.0.5` is the backup host's address as the database server sees it; without `--allow-from`, `init` works it out from the route to the server.

- **TLS is required.** Postgres targets get `sslmode: verify-full`, so the connection is encrypted and the server's certificate is checked against `sslrootcert`; MongoDB targets get `tls=true`. `pentym doctor` fails a remote target without TLS and warns when the certificate is not verified.
- **Access rules.** For Postgres, `hostssl` lines that accept only TLS connections from the backup host:

  ```text
  hostssl  all          pentym_backup,pentym_restore  10.0.0.5/32  scram-sha-256
  hostssl  replication  pentym_backup,pentym_repl     10.0.0.5/32  scram-sha-256
  ```

  Restores connect as `pentym_restore` from wherever they run: add that machine's address too. For MongoDB, `--print-mongo --allow-from` restricts `pentym_backup` to the backup host (`authenticationRestrictions`), and the server needs `net.tls.mode: requireTLS`.
- **Passwords** are references to files under `/etc/pentym/secrets/`, one per role: create each, readable only by root, before `pentym agent install`, which hands them to the service user.
- **Several targets.** Add more targets to the config; one agent captures them all. Run a second backup host with the same config for failover: the two agents share each target's capture lease, and the standby takes over within about 2 minutes if the first stops.

## Kubernetes

```sh
pentym init --setup kubernetes
```

One Deployment per target, with 2 replicas that fail over through the repository lease. The config uses `env:` references, which the Deployment fills from a Secret. [Run the agent on Kubernetes](kubernetes.md) has the manifests.

## Choosing the mode

`init` also asks how much recent data you could afford to lose:

| Answer | Mode | What you get |
| --- | --- | --- |
| Seconds to minutes | The agent, as a service, with a daily base backup | Point-in-time recovery to seconds before a mistake, event detection, alerts |
| Up to a day | A daily `pentym backup` from cron, no agent | Snapshots only: you restore to the last one |

You can switch later: both modes write the same repository.

## Limitations

- Peer authentication is Postgres-only, and needs the agent on the database host; MongoDB always uses a password or a client certificate.
- `max_rate` caps reading for base backups only; continuous capture is not throttled, since it carries only new writes.
- The backup host's address in the access rules is a guess when `init` works it out: check it, especially behind NAT.
