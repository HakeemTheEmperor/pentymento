# Recording the demo

The README's GIF is the two-act demo of PRD 11.2: a table dropped on Postgres, the Slack alert with the command that undoes it, the restore before the event while later writes stay; then the same for a MongoDB collection; then `status`, `verify` and the headline numbers. It is recorded from [demo.tape](demo.tape) with [VHS](https://github.com/charmbracelet/vhs), so it can be recorded again, and every frame is real output (Brand 9.2, 9.3).

The same steps run in CI as `TestDemo` ([cmd/pentym/demo_integration_test.go](../../cmd/pentym/demo_integration_test.go), script in `cmd/pentym/testdata/demo/demo.txtar`), so the recording shows what the tests check.

## What you need

A Linux machine you can throw away, or a WSL distribution with systemd: the recording installs the agent as a service, creates the `pentym` user and runs two database containers. You need root, Docker, Go, VHS and the JetBrains Mono font.

## Record

From the repository root:

```sh
go build -o /usr/local/bin/pentym ./cmd/pentym
sudo bash docs/demo/setup.sh
sudo vhs docs/demo/demo.tape
```

`setup.sh` starts Postgres (pgbench's tables at scale 10 in the database `app`) and a MongoDB replica set (1,000 documents in `shop.orders`) in Docker, creates pentym's roles and users, writes `/etc/pentym/config.yaml` with its secrets in `/etc/pentym/secrets`, and starts a stand-in Slack webhook ([internal/devtools/demoslack](../../internal/devtools/demoslack/main.go)) that appends each alert to `/tmp/pentym-demo-slack.txt`, which the recording shows. Running it again starts over.

The passphrases are example values, `demo passphrase one` and `two`; database passwords are random. The hidden steps of the tape only set the prompt, define `psql` and `mongosh` as shortcuts into the containers, type the passphrase at pentym's prompt, and give the repository to the service user after `init` and the first backups ran as root.

The tape waits fixed times for the restores and the verification. If one has not finished when the next command is typed, raise its `Sleep`. The GIF should stay about 60 to 90 seconds; any part shown faster than real time must say so on screen.

## Afterwards

```sh
sudo pentym agent uninstall
docker rm -f pentym-demo-pg pentym-demo-mg
pkill -f demoslack
```
