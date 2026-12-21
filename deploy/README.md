# Deployment files

## Container image

[`docker/Dockerfile`](docker/Dockerfile) builds the pentym image for amd64 and arm64: the agent, running as the non-root user 65532, with the PostgreSQL 18 client tools (for servers 16 to 18) and the MongoDB Database Tools. Build it from the repository root:

```sh
docker buildx build -f deploy/docker/Dockerfile --platform linux/amd64,linux/arm64 --build-arg VERSION=1.0.0 -t pentym:1.0.0 .
```

It reads its config from `/etc/pentym/config.yaml`, keeps `work_dir` under `/var/cache` (mount a writable volume there) and runs `pentym agent` unless given another command. Restores and verify start side instances, which this image cannot: run them on a host with Docker or the server binaries.

## Kubernetes

[`kubernetes/`](kubernetes) holds an example for one target, applied with `kubectl apply -k deploy/kubernetes` once edited:

| File | What |
| --- | --- |
| `configmap.yaml` | The agent's config: secrets only as `env:` references |
| `secret.yaml` | An example of the Secret holding them; create the real one from your secret store |
| `deployment.yaml` | Two replicas competing for the target's capture lease, `terminationGracePeriodSeconds: 45`, non-root with a read-only root filesystem, and probes on the health port, bound to the pod IP |

Make one Deployment, ConfigMap and Secret per target. When the replica holding the lease stops, the other takes over: at once after a graceful stop, within about 2 minutes and 15 seconds after a crash. [`kubernetes-test/`](kubernetes-test) runs the same manifests in a kind cluster and kills the holder, in the [install pipeline](../.github/workflows/install.yml).

## Monitoring

| File | What |
| --- | --- |
| [`grafana/pentymento.json`](grafana/pentymento.json) | A Grafana dashboard (Grafana 10 or later) showing every pentym metric, per target: PITR window, time since the last backup, verify results, capture lease, capture lag, retained WAL, oplog window, destructive events, upload queue, job durations and failures, repository size, deduplication and storage requests |
| [`prometheus/pentymento-alerts.yml`](prometheus/pentymento-alerts.yml) | Example Prometheus alert rules mirroring the critical notifications, at the thresholds pentym uses |

To use them:

1. Let Prometheus scrape the agent's metrics. The control socket serves `/metrics` locally; for a Prometheus server, turn on the health port, which serves only `/health`, `/ready` and `/metrics`:

   ```yaml
   agent:
     health_listen: 127.0.0.1:9187   # or the pod IP
   ```

   ```yaml
   # prometheus.yml
   scrape_configs:
     - job_name: pentym
       static_configs:
         - targets: ["db-host-1:9187"]
   rule_files:
     - pentymento-alerts.yml
   ```

2. In Grafana, import `grafana/pentymento.json` (Dashboards → New → Import) and choose your Prometheus data source.
3. The backup-age rule assumes daily backups: set its `36 * 3600` to 1.5× your backup interval.

pentym's own [notifications](../docs/reference/config.md#notifications) need none of this; the rules are for teams that already alert from Prometheus.
