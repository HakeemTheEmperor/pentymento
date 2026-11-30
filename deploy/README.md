# Deployment files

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
