# Change passphrases and rotate keys

Every way to unlock the repository is a **key slot**: a passphrase, an age identity or a paper recovery code. Every slot opens the same keys, so changing who can unlock is a matter of adding and removing slots. Rotating the repository's key pair is a separate, rarer step.

| You want to | Do |
| --- | --- |
| Change a passphrase, or hand access to someone new | [Add a slot, then remove the old one](#replace-a-slot) |
| Remove someone's access | [Remove their slot](#remove-a-slot), and rotate if they may have kept a copy of the key |
| Give the agent or CI its own credential | [Add an agent slot, or a slot per system](#a-slot-per-system) |
| Respond to a suspected key compromise | [Rotate the key pair](#rotate-the-key-pair) |

```sh
pentym key list
```

lists the slots, with their ID, kind (`passphrase`, `age`, `paper`), scope (`full` or `agent`) and label, and warns when only one full slot is left.

## Replace a slot

```sh
pentym key add --label "alice 2027"
pentym key list
pentym key remove <old slot id>
```

`key add` first unlocks with an existing full slot, then asks for the new passphrase twice. Check the new slot unlocks (any command that needs a full slot, such as `pentym check --slot <new id>`) before removing the old one. pentym refuses to remove the last full slot ([PTM-4002](../errors/PTM-4002.md)).

Without a terminal, give the new passphrase as a reference: `pentym key add --key env:NEW_PASSPHRASE`.

## Remove a slot

```sh
pentym key remove <slot id>
```

That way of unlocking stops working at once. It cannot undo what was already learned: whoever held that slot's secret could have copied the repository's keys. If that is possible, [rotate the key pair](#rotate-the-key-pair) too.

## A slot per system

Give each system its own slot, so you can revoke one without touching the others:

```sh
pentym key add --agent --label "agent db-1"    # writes backups, never reads them
pentym key add --label "ci verify"              # full: for verify and prune in CI
pentym key add --age-recipient age1... --label "ops automation"
```

An **agent slot** holds only what writing needs; the agent refuses a full slot unless you set `agent.write_only: false`. An **age slot** is unlocked by an age identity (`AGE-SECRET-KEY-1…`) instead of a passphrase, which suits automation that already manages age keys.

## Keep a paper recovery code

```sh
pentym key export --paper
```

adds a full slot unlocked by a recovery code, printed once and stored nowhere. Write it down and keep it offline, away from the passphrases. If every passphrase is lost, it is the only way back in: losing every full slot and every paper code makes every backup unreadable, by design.

## Rotate the key pair

```sh
pentym key rotate
```

generates a new key pair and re-wraps every data key in the index and every log segment's key to it. Packs are never rewritten, so it is fast however large the repository is. It holds the exclusive lock, so run it when no backup is running; if it is interrupted, everything stays readable and running it again finishes.

Slots stay as they are: rotate after removing the suspect slot, not instead of it.

## Limitations

- Rotation protects data written after it. Packs keep each data key wrapped to the key pair of their day, so whoever holds a previous private key can still read data written before the rotation. The only full remedy is a new repository and fresh backups.
- Key slots protect the keys, not individual backups: there is no per-target or per-snapshot access control in v1.
- `pentym key` commands need a full slot (except `list`), and every change is journaled, with the reference used but never the secret.
