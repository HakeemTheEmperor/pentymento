# Message reference

Errors and warnings you can act on carry a message ID such as `PTM-1203`. Run a command with `-v`, or with `--json`, to see the ID; each ID has a page here explaining the cause, the impact and the fix.

IDs are permanent: an ID is never reused and never changes meaning.

| Block | Area |
| --- | --- |
| 1xxx | Configuration and secrets |
| 2xxx | Database connection and privileges |
| 3xxx | Storage and repository |
| 4xxx | Keys |
| 5xxx | Capture and gaps |
| 6xxx | Restore |
| 7xxx | Verify and check |
| 8xxx | Agent and lease |
| 9xxx | Notifications |

| ID | Name |
| --- | --- |
| [PTM-1001](PTM-1001.md) | plaintext-secret-rejected |
| [PTM-1002](PTM-1002.md) | plaintext-secret-file-readable |
| [PTM-1003](PTM-1003.md) | config-invalid |
| [PTM-1004](PTM-1004.md) | secret-env-unset |
| [PTM-1005](PTM-1005.md) | secret-file-unreadable |
| [PTM-1006](PTM-1006.md) | secret-keychain-missing |
| [PTM-1007](PTM-1007.md) | secret-command-failed |
| [PTM-1008](PTM-1008.md) | config-not-found |
| [PTM-1009](PTM-1009.md) | repository-not-configured |
| [PTM-2001](PTM-2001.md) | postgres-connect-failed |
| [PTM-2002](PTM-2002.md) | postgres-version-unsupported |
| [PTM-2003](PTM-2003.md) | postgres-replication-missing |
| [PTM-2004](PTM-2004.md) | postgres-role-too-privileged |
| [PTM-2005](PTM-2005.md) | postgres-wal-level-minimal |
| [PTM-2006](PTM-2006.md) | postgres-replication-refused |
| [PTM-2007](PTM-2007.md) | mongodb-connect-failed |
| [PTM-2008](PTM-2008.md) | mongodb-version-unsupported |
| [PTM-2009](PTM-2009.md) | mongodb-privilege-missing |
| [PTM-2010](PTM-2010.md) | mongodb-role-too-privileged |
| [PTM-2011](PTM-2011.md) | mongodb-standalone |
| [PTM-2012](PTM-2012.md) | mongodb-sharded-unsupported |
| [PTM-2013](PTM-2013.md) | postgres-restore-cannot-create |
| [PTM-3001](PTM-3001.md) | repository-format-newer |
| [PTM-3002](PTM-3002.md) | repository-not-found |
| [PTM-3003](PTM-3003.md) | repository-exists |
| [PTM-3004](PTM-3004.md) | repository-locked |
| [PTM-3005](PTM-3005.md) | conditional-create-unsupported |
| [PTM-4001](PTM-4001.md) | key-slot-unlock-failed |
| [PTM-4002](PTM-4002.md) | last-full-slot |
| [PTM-4003](PTM-4003.md) | insecure-test-mode-remote |
| [PTM-4004](PTM-4004.md) | no-unlock-secret |
| [PTM-4005](PTM-4005.md) | too-few-key-slots |
| [PTM-4006](PTM-4006.md) | one-full-key-slot |
| [PTM-4007](PTM-4007.md) | agent-slot-can-read |
| [PTM-5001](PTM-5001.md) | capture-gap |
| [PTM-6001](PTM-6001.md) | no-instance-provider |
| [PTM-6002](PTM-6002.md) | restore-point-unreachable |
| [PTM-6003](PTM-6003.md) | restore-object-exists |
| [PTM-6004](PTM-6004.md) | restore-object-missing |
| [PTM-7001](PTM-7001.md) | object-missing |
| [PTM-7002](PTM-7002.md) | object-corrupt |
| [PTM-7003](PTM-7003.md) | pack-unindexed |
| [PTM-7004](PTM-7004.md) | object-stray |
| [PTM-8001](PTM-8001.md) | capture-lease-held |

## Page template

Each page is `docs/errors/<ID>.md`, published at `https://pentymento.dev/errors/<ID>`:

```markdown
# PTM-NNNN: <short name>

<the message as printed, with placeholders>

## Cause

## Impact

## Fix
```
