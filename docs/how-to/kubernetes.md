# Run the agent on Kubernetes

Run one Deployment per target, with two replicas. Both replicas compete for the target's capture lease in the repository: one captures, the other waits, and takes over if the first stops. The example manifests are in [`deploy/kubernetes`](../../deploy/kubernetes).

## 1. Build or pull the image

The image runs `pentym agent` as the non-root user 65532, with the PostgreSQL 18 client tools (for servers 16 to 18) and the MongoDB Database Tools. Build it from the repository root:

```sh
docker buildx build -f deploy/docker/Dockerfile --platform linux/amd64,linux/arm64 --build-arg VERSION=1.0.0 -t <registry>/pentym:1.0.0 --push .
```

`<registry>` is your registry. Set the same image in `deployment.yaml`.

## 2. Write the config

`pentym init --setup kubernetes` writes a config with every secret as an `env:` reference. Or edit [`configmap.yaml`](../../deploy/kubernetes/configmap.yaml), which holds one target:

- `repository`: a bucket. A local directory does not work across replicas; see [S3, R2 and other buckets](s3-and-r2.md).
- `repository.key: env:PENTYM_AGENT_KEY`: an **agent** key slot's passphrase (`pentym key add --agent`). It writes backups but cannot read them, so the cluster never holds a key that opens your backup history.
- `host`: the database's Service, such as `postgres.prod.svc.cluster.local`.
- `sslmode`: `verify-full` with `sslrootcert` when the database serves TLS with a certificate you can verify; the example's `require` encrypts without checking the certificate, which `pentym doctor` warns about.

## 3. Create the Secret

[`secret.yaml`](../../deploy/kubernetes/secret.yaml) shows the keys the config's `env:` references name. Create the real one from your secret store rather than committing it:

```sh
kubectl create secret generic pentym-prod-pg \
  --from-literal=PENTYM_AGENT_KEY="$(op read op://ops/pentym/agent-key)" \
  --from-literal=PGPASSWORD_BACKUP="$(op read op://ops/pentym/backup-password)" \
  --from-literal=PGPASSWORD_REPL="$(op read op://ops/pentym/repl-password)" \
  --from-literal=AWS_ACCESS_KEY_ID=... --from-literal=AWS_SECRET_ACCESS_KEY=...
```

Here `op read` is 1Password's CLI; use your own store. On EKS, prefer IRSA for the bucket and leave the AWS keys out: without `credentials`, pentym uses the default credential chain.

## 4. Apply

```sh
kubectl apply -k deploy/kubernetes
kubectl logs -l app.kubernetes.io/instance=prod-pg --prefix
```

One pod logs that it holds the lease and starts capturing; the other waits. [`deployment.yaml`](../../deploy/kubernetes/deployment.yaml) sets:

| Setting | Why |
| --- | --- |
| `replicas: 2`, `maxSurge: 0` | One standby; a rollout never runs three |
| `terminationGracePeriodSeconds: 45` | The agent's graceful stop takes up to 30 seconds and releases the lease, so the standby takes over at once |
| `PENTYM_AGENT__HEALTH_LISTEN=$(POD_IP):9187` | The health port, for `/health`, `/ready` and `/metrics` probes; the control API is never on it |
| `runAsNonRoot`, read-only root filesystem | The agent needs to write only `work_dir`, on an `emptyDir` |

## 5. Check failover

```sh
kubectl delete pod <the pod holding the lease>
pentym status
```

After a graceful stop the standby takes over within 15 seconds; after a crash, within about 2 minutes and 15 seconds, when the lease has stood unchanged for 2 minutes. `pentym status` shows the new holder.

## Limitations

- The image runs the agent: capture, backups and schedules. Restores and verification start side instances, which a pod cannot; run them on a machine with Docker or the database's binaries.
- Scheduled verify, prune and check need a full key slot, which the agent should not hold; run them from CI ([GitHub Actions](github-actions.md)) or an admin machine.
- Each target needs its own Deployment, ConfigMap and Secret.
