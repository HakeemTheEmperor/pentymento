# Operations guide

How-to guides for running Pentymento in production. Each solves one task; start with the [quick start](../tutorials/quick-start.md) if you have not set Pentymento up yet.

## Set up

| Guide | For |
| --- | --- |
| [Choose a deployment setup](deployment-setups.md) | All on one host, a dedicated backup host, or Kubernetes, and what `init` configures for each |
| [Create the minimal database roles](minimal-roles.md) | Least-privilege roles for backups, capture and restores, and what `doctor` checks |
| [Keep backups in S3, R2 or another bucket](s3-and-r2.md) | Bucket configuration, credentials per machine, and egress costs |
| [Protect backups with S3 Object Lock](object-lock.md) | Making recent history undeletable, even by credentials that may delete |
| [Run the agent on Kubernetes](kubernetes.md) | A Deployment per target, with two replicas that fail over |

## Run

| Guide | For |
| --- | --- |
| [Verify backups and prune in GitHub Actions](github-actions.md) | Weekly restore-based verification and daily retention, with a full key slot kept off the database host |
| [Change passphrases and rotate keys](rotate-keys.md) | Adding and removing key slots, paper recovery codes, and key-pair rotation |
| [Troubleshooting](troubleshooting.md) | Common errors, the agent's logs, restores, and getting help |

Alerts and monitoring are configured in [Notifications](../reference/config.md#notifications) and, for Prometheus and Grafana, in [`deploy/`](../../deploy/README.md#monitoring).
