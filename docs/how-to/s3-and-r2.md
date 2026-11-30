# Keep backups in S3, R2 or another bucket

A repository can live in any S3-compatible bucket: AWS S3, Cloudflare R2, Backblaze B2, Wasabi, DigitalOcean Spaces or MinIO. Keeping it off the database host means a lost host never takes its backups with it.

## 1. Create the bucket

Create a private bucket, with versioning off unless you use [Object Lock](object-lock.md), and no lifecycle rules over pentym's prefix: pentym applies retention itself, and a rule that expires or moves its objects breaks backups behind its back ([PTM-3009](../errors/PTM-3009.md)).

## 2. Configure the repository

**AWS S3:**

```yaml
repository:
  s3:
    bucket: acme-pentym
    prefix: prod
    region: eu-west-1
```

**Cloudflare R2:**

```yaml
repository:
  s3:
    bucket: acme-pentym
    region: auto
    endpoint: https://<account id>.r2.cloudflarestorage.com
    credentials:
      access_key_id: env:R2_ACCESS_KEY_ID
      secret_access_key: env:R2_SECRET_ACCESS_KEY
```

**MinIO**, and services that need the bucket in the path:

```yaml
repository:
  s3:
    bucket: pentym
    region: us-east-1
    endpoint: https://minio.internal:9000
    path_style: true
```

`<account id>` is your Cloudflare account's ID. The endpoint must use https, except on the loopback interface.

## 3. Give each machine the right credentials

Without `credentials`, pentym uses the AWS default chain: `AWS_*` environment variables, the shared credentials file, then an instance role, IRSA or OIDC. Prefer it wherever it works: no secret lives in the config.

Give the agent credentials that cannot delete, and keep deleting for the machine that prunes:

| Who | Needs | AWS IAM actions |
| --- | --- | --- |
| Agent and `pentym backup` | Read, list and write; never delete | `s3:GetObject`, `s3:PutObject`, `s3:ListBucket`, `s3:AbortMultipartUpload` |
| Restore, verify, `check` | Read and list (and write for their records and locks) | The agent's set |
| `prune`, key rotation, `repo` commands | Everything, including delete | The agent's set, plus `s3:DeleteObject` |
| `pentym doctor` (optional) | Read the bucket's settings | `s3:GetBucketObjectLockConfiguration`, `s3:GetLifecycleConfiguration` |

The agent can still read objects, but they are encrypted and it holds no key that decrypts backups. Without delete, a compromised database host cannot erase history; [Object Lock](object-lock.md) protects it even from credentials that can.

## 4. Create the repository and check

```sh
pentym init
pentym doctor
```

`init` tests that the bucket honours conditional writes (`If-None-Match: *`) and records the result. Locks and capture leases rely on it; on storage without it they fall back to a weaker protocol, and `init` and `doctor` warn ([PTM-3005](../errors/PTM-3005.md)). `doctor` also reports the bucket's Object Lock retention and lifecycle rules.

## Costs

Backups mostly write; restores, verification and `pentym check --full` read back, and most providers charge for reads leaving their network (egress). Cloudflare R2 charges nothing for egress; AWS S3 charges per GB read out of the region. A weekly `verify --level standard` reads the latest snapshot in full, so count it when choosing.

## Limitations

- Google Cloud Storage and Azure Blob Storage are not supported in v1, except through an S3-compatible gateway.
- Uploads are retried with backoff for up to 5 minutes per request; a longer outage fails the backup, which the next run repeats.
- Storage classes that delay reads (S3 Glacier, Deep Archive) cannot hold a repository: restores read chunks directly.
