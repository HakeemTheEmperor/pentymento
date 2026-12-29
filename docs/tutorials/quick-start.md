# Quick start: your first backup in five minutes

You will set up Pentymento on a Linux server that runs Postgres, take a first snapshot, and start the agent, which captures every change from then on. You need:

- root (`sudo`) on the server;
- Postgres 16, 17 or 18 on it, with `wal_level` at its default, `replica`;
- a place for backups: a local directory, as here, or an [S3-compatible bucket](../how-to/s3-and-r2.md);
- Go 1.26 or newer, to install `pentym`; the README lists [the other ways](../../README.md#install).

For MongoDB, or a database on another host, the steps are the same; `pentym init` asks and adapts them. [Deployment setups](../how-to/deployment-setups.md) explains each.

## 1. Install pentym

```sh
go install github.com/HakeemTheEmperor/pentymento/cmd/pentym@latest
sudo install "$(go env GOPATH)/bin/pentym" /usr/local/bin/pentym
pentym --version
```

A package or release archive works as well, as long as `sudo` finds `pentym`: `sudo` does not search Homebrew's directory on Linux, so put the binary in `/usr/local/bin`.

## 2. Answer init's questions

```sh
sudo pentym init
```

With no config yet, `init` asks a few questions, writes `/etc/pentym/config.yaml`, then creates the encrypted repository. For this tutorial, answer:

| Question | Answer |
| --- | --- |
| Where does pentym run? | 1, on the database host |
| Where should backups be kept? | Enter, for `/var/lib/pentym/repository` |
| Which database? | 1, Postgres |
| A name for it | Enter, for `main-pg` |
| The database restores load tables into | your application's database, such as `app` |
| How much recent data could you afford to lose? | 1, seconds to minutes: the agent |
| Save the agent slot's passphrase? | 1, yes |

Then it asks for three passphrases, each twice:

1. **The first full key slot**: it unlocks every backup. Keep it in your password manager.
2. **A second one**, or leave it empty to get a **paper recovery code** instead. Losing every way to unlock the repository makes every backup unreadable, so `init` insists on two.
3. **The agent slot**: it lets the agent write backups but never read them. `init` saves it in `/etc/pentym/agent.key`, readable only by root.

Write the paper recovery code down if you chose one: it is shown once and stored nowhere.

`init` ends with the storage it expects you to need, the access rules for Postgres, and the next steps. On the database host, the config connects over the Unix socket with peer authentication, so there are no database passwords, and caps base backups at 50 MB/s so they leave the database disk bandwidth.

## 3. Create the roles pentym connects as

Pentymento connects with three roles that each have only what they need: `pentym_backup` and `pentym_repl` (`REPLICATION`, not superuser) and `pentym_restore` (create tables in one schema).

```sh
sudo pentym init --print-sql --setup same-host --database app > pentym-roles.sql
sudo -u postgres psql -d app -v ON_ERROR_STOP=1 -f pentym-roles.sql
```

Replace `app` with the database you gave `init`. The end of the file, as comments, holds the lines to add to `pg_hba.conf` and `pg_ident.conf`: they let the system users `pentym` (the agent) and `root` (you, with `sudo`) log in as those roles. Add them above the existing lines, then reload Postgres:

```sh
sudo -u postgres psql -c 'SHOW hba_file' -c 'SHOW ident_file'
sudo -u postgres psql -c 'SELECT pg_reload_conf()'
```

## 4. Check everything

```sh
sudo pentym doctor
```

Every row should be ✓ or a warning you understand. A ✗ says what is wrong and what to run; fix it and run `doctor` again. [Troubleshooting](../how-to/troubleshooting.md) covers the common ones.

## 5. Take your first snapshot

```sh
sudo pentym backup main-pg
```

It streams the database straight into the repository, deduplicated, compressed and encrypted, and prints the snapshot's ID. `sudo pentym list` shows it.

## 6. Start the agent

```sh
sudo pentym agent install
sudo chown -R pentym /var/lib/pentym/repository
sudo pentym agent start
```

`install` creates the `pentym` system user and a systemd unit, and gives the agent its config and key. The agent needs to write the repository directory, hence `chown`. From now on it streams every WAL segment into the repository, detects destructive operations, and takes a base backup daily at 02:00.

## 7. See what is protected

```sh
sudo pentym status
```

(`sudo`, because the config now belongs to the `pentym` user.) The **PITR WINDOW** column is the span you can restore to, and it grows from now on. The window is real, not configured: a gap would show here.

## Next

- [Undo your first DROP](undo-a-drop.md): drop a table on purpose and bring it back.
- [Set up alerts](../reference/config.md#notifications), so a dropped table or a failed backup reaches Slack or your webhook.
- [Verify backups in GitHub Actions](../how-to/github-actions.md), and run `pentym prune` from there: both need a full key slot, which stays off the database host.
