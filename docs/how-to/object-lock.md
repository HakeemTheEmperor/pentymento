# Protect backups with S3 Object Lock

The agent's credentials should never be able to delete backups ([S3, R2 and other buckets](s3-and-r2.md#3-give-each-machine-the-right-credentials)). S3 Object Lock goes further: for a set period, no one can remove an object version, not even credentials that may delete, so ransomware on a machine with your prune credentials still cannot erase recent history.

Pentymento is built for it: it never rewrites an object, except lock and lease records, which it overwrites to renew them, and key rotation.

## 1. Create a bucket with Object Lock

Object Lock can only be turned on when a bucket is created, and it turns on versioning. On AWS:

```sh
aws s3api create-bucket --bucket acme-pentym --region eu-west-1 \
  --create-bucket-configuration LocationConstraint=eu-west-1 \
  --object-lock-enabled-for-bucket
```

## 2. Set a default retention no longer than the PITR window

```sh
aws s3api put-object-lock-configuration --bucket acme-pentym \
  --object-lock-configuration '{"ObjectLockEnabled": "Enabled", "Rule": {"DefaultRetention": {"Mode": "GOVERNANCE", "Days": 7}}}'
```

- Use **at most** your `retention.pitr_window` (default `7d`). Prune removes what the policy no longer needs; a version locked for longer stays stored, and billed, until its lock ends.
- **GOVERNANCE** lets an account with `s3:BypassGovernanceRetention` remove versions in an emergency; **COMPLIANCE** lets no one, not even the account's root user, until the period ends. Start with GOVERNANCE.

## 3. Clean up old versions

With versioning, a delete adds a delete marker and keeps the old version. Add a lifecycle rule that removes noncurrent versions once their lock has ended, and expired delete markers:

```json
{
  "Rules": [{
    "ID": "pentym-noncurrent",
    "Status": "Enabled",
    "Filter": {"Prefix": ""},
    "NoncurrentVersionExpiration": {"NoncurrentDays": 8},
    "Expiration": {"ExpiredObjectDeleteMarker": true},
    "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 2}
  }]
}
```

```sh
aws s3api put-bucket-lifecycle-configuration --bucket acme-pentym --lifecycle-configuration file://lifecycle.json
```

Set `NoncurrentDays` a day past the lock period. This rule only touches versions pentym already deleted, so `pentym doctor` does not flag it; a rule that expires or moves current objects is flagged ([PTM-3009](../errors/PTM-3009.md)).

## 4. Check

```sh
pentym doctor
```

`bucket object lock` shows the mode and period, and warns when the period outlasts `retention.pitr_window` ([PTM-3008](../errors/PTM-3008.md)). Give doctor's credentials `s3:GetBucketObjectLockConfiguration` and `s3:GetLifecycleConfiguration` to read them.

## Limitations

- Lock and lease records under `locks/` are overwritten every 30 seconds while an agent runs; under Object Lock each overwrite is a new version, locked for the period. They are small, but they add up: about 3,000 versions a day per target.
- A lock that forbids overwriting objects, not only deleting them, must not cover the `locks/` prefix: leases could not be renewed, and capture would stop.
- Object Lock protects stored versions; it does not stop new writes. Credentials that can write could still add garbage, which `pentym check` would find.
- Some S3-compatible services implement locks differently, or not at all; on a service whose lock refuses deletes, prune's deletes of locked objects fail until the lock ends.
