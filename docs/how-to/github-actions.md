# Verify backups and prune in GitHub Actions

Verify and prune read backups, so they need a **full** key slot, which should never sit on the database host. A CI runner is a good home for them: it starts fresh each time, has Docker for side instances, and keeps the key in a protected secret. This workflow verifies a target's latest snapshot every week and applies retention every day.

## 1. Give CI access to the bucket

Use OIDC instead of static keys. On AWS, create an IAM role that trusts GitHub's OIDC provider for your repository and allows `s3:GetObject`, `s3:PutObject`, `s3:ListBucket`, `s3:AbortMultipartUpload` and, for prune, `s3:DeleteObject` on the bucket. pentym picks the role's credentials up from the default chain.

## 2. Store the full slot's passphrase

Add a key slot for CI, so you can revoke it alone:

```sh
pentym key add --label ci
```

Store the passphrase as the secret `PENTYM_KEY` in a GitHub [environment](https://docs.github.com/en/actions/deployment/targeting-different-environments/using-environments-for-deployment) named `backups`, limited to the `main` branch. Add required reviewers if you want a person to approve each run that can read backups; scheduled runs then wait for approval.

## 3. Add the config

Commit `.github/pentym.yaml`. Verify and prune read only the repository, so the target needs no connection settings:

```yaml
repository:
  s3:
    bucket: acme-pentym
    prefix: prod
    region: eu-west-1
  key: env:PENTYM_KEY
targets:
  prod-pg:
    engine: postgres
```

## 4. Add the workflow

`.github/workflows/backups.yml`:

```yaml
name: backups

on:
  schedule:
    - cron: "30 3 * * *"   # prune, every day
    - cron: "0 4 * * 0"    # verify, Sundays
  workflow_dispatch:

permissions:
  contents: read
  id-token: write   # for the AWS OIDC role

jobs:
  backups:
    runs-on: ubuntu-latest
    environment: backups
    timeout-minutes: 360
    env:
      PENTYM_CONFIG: .github/pentym.yaml
      PENTYM_KEY: ${{ secrets.PENTYM_KEY }}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: stable
      - run: go install github.com/HakeemTheEmperor/pentymento/cmd/pentym@latest
      - uses: aws-actions/configure-aws-credentials@v4
        with:
          role-to-assume: arn:aws:iam::<account>:role/pentym-ci
          aws-region: eu-west-1
      - name: verify
        if: github.event.schedule == '0 4 * * 0' || github.event_name == 'workflow_dispatch'
        run: pentym verify prod-pg --level standard
      - name: prune
        if: github.event.schedule == '30 3 * * *' || github.event_name == 'workflow_dispatch'
        run: pentym prune --yes
```

`<account>` is your AWS account ID. Without a terminal, pentym reads the passphrase from `PENTYM_KEY` through the config's `env:` reference, and `prune --yes` applies retention without asking.

## What happens

- `pentym verify` restores the latest snapshot into a side instance in Docker, replays the stored WAL, and checks the levels of the `standard` preset (L0 to L4). It exits with code 7 if anything fails, which fails the job, and records the run in the repository, where `pentym status` shows it as LAST VERIFY.
- `pentym prune` forgets what no retention rule keeps and deletes packs nothing uses, under the exclusive lock. If a backup holds its lock at that moment, prune says so and exits with code 1; the next run collects the rest.
- With [notifications](../reference/config.md#notifications) in the config, a failed verify also raises a critical `verify_failed` alert.

## Limitations

- The runner needs disk for the side instance, about the size of the database; GitHub's standard runners have about 14 GB free. Use a larger runner, or a self-hosted one, for bigger databases.
- A run that takes longer than `--time-limit` (default `6h`) fails; GitHub stops jobs at 6 hours anyway.
- Egress: verify reads the snapshot in full from the bucket, which most providers charge for; see [Costs](s3-and-r2.md#costs).
