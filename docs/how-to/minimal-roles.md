# Create the minimal database roles

Pentymento connects with a separate role for each job, each with only what that job needs, so a leaked credential can do as little as possible. `pentym init` prints them; `pentym doctor` checks them, and flags too much privilege as well as too little.

| Role | Job | Postgres | MongoDB |
| --- | --- | --- | --- |
| `pentym_backup` | Base backups, inventories, the catalog timeline | `LOGIN REPLICATION`; member of `pg_read_all_settings` and `pg_read_all_stats`; not a superuser | `backup` and `read` on `local` |
| `pentym_repl` | Continuous WAL capture | `LOGIN REPLICATION` | — (the backup user reads the oplog) |
| `pentym_restore` | Loading restored tables or collections into production | `LOGIN`, `CONNECT` on the database, `USAGE, CREATE` on one schema | `restore` |

The restore role cannot read backups or write elsewhere, and the backup roles cannot write to your data. The canary (`targets.<name>.canary`), if you turn it on, needs a fourth role that writes one table; see [config](../reference/config.md#keys).

## Postgres

```sh
pentym init --print-sql --database app --schema public > pentym-roles.sql
sudo -u postgres psql -d app -v ON_ERROR_STOP=1 -f pentym-roles.sql
```

- `--database` and `--schema` are where restores load tables: your application's database and schema. Defaults: `postgres` and `public`.
- At the end, psql's `\password` asks for each role's password, so none is ever written in the file or your shell history. Put each in the file or variable the config's `password:` reference names.
- `--setup same-host` makes the roles password-free, for peer authentication over the Unix socket, and adds the `pg_hba.conf` and `pg_ident.conf` lines as comments. `--setup separate-host --allow-from <address>` adds `hostssl` lines for that address. See [Deployment setups](deployment-setups.md).
- Since Postgres 15, the `public` schema no longer lets every role create tables, so the grant to `pentym_restore` is needed ([PTM-2013](../errors/PTM-2013.md)).

`pentym_repl` is optional: without `credentials.replication`, capture uses `pentym_backup`, which has `REPLICATION` too. A separate role lets you revoke one without the other.

## MongoDB

```sh
pentym init --print-mongo > pentym-users.js
mongosh "<uri of the primary, as a user administrator>"
```

Then, in mongosh, `load("pentym-users.js")`. `passwordPrompt()` asks for each password. `--allow-from <address>` lets `pentym_backup` log in only from that address. With MongoDB x.509 authentication, create the users in `$external` with the same roles instead, and leave `credentials.backup.user` empty.

## Check them

```sh
pentym doctor
```

`doctor` connects as each configured role and reports, per target:

| Row | Fails when | Warns when |
| --- | --- | --- |
| `backup role` | `REPLICATION` (Postgres) or `backup` and `read` on `local` (MongoDB) is missing; `wal_level` is `minimal`; no WAL sender is free; replication connections are refused | The role is a superuser, or has `CREATEROLE`, `CREATEDB`, `BYPASSRLS` or `pg_write_all_data`; the MongoDB user can write ([PTM-2004](../errors/PTM-2004.md), [PTM-2010](../errors/PTM-2010.md)) |
| `replication role` | It lacks `REPLICATION`, or cannot read the oplog | It has more than that |
| `restore role` | It cannot create tables in any schema of the database, or lacks `restore` | It is a superuser, or has `REPLICATION`, `CREATEDB` or the like, or `root` and other admin roles |

## Limitations

- `doctor` checks roles and attributes, not every table grant: a backup role that was granted `UPDATE` on one table is not flagged.
- The restore role creates tables in one schema; to restore into several schemas, grant it `USAGE, CREATE` on each.
- MongoDB's `restore` role can write to any database; there is no narrower built-in role that `mongorestore` works with.
