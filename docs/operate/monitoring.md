---
description: Metrics, alerts and log messages of openapi-autoroute.
---
# Monitoring

## Start with these alerts

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata: {name: openapi-autoroute, namespace: openapi-autoroute}
spec:
  groups:
    - name: openapi-autoroute
      rules:
        - alert: AutorouteStopped
          expr: absent(autoroute_last_cycle_timestamp_seconds) or time() - max(autoroute_last_cycle_timestamp_seconds) > 300
          for: 5m
          annotations: {summary: "Routes no longer follow the services"}
        - alert: AutorouteConfigInvalid
          expr: autoroute_config_up == 0
          for: 5m
          annotations: {summary: "The configuration is broken, the previous one is in use"}
        - alert: AutorouteRejected
          expr: autoroute_rejected_routes > 0 or autoroute_rejected_policies > 0
          for: 5m
          annotations: {summary: "The gateway refused a route or a policy of {{ $labels.service }}"}
        - alert: AutorouteDocumentUnusable
          expr: autoroute_spec_up == 0
          for: 15m
          annotations: {summary: "The document of {{ $labels.service }} cannot be read"}
        - alert: AutorouteRemovalsHeld
          expr: autoroute_removals_held == 1
          annotations: {summary: "Too many endpoints of {{ $labels.service }} disappeared at once"}
        - alert: AutoroutePodsWaiting
          expr: autoroute_gated_pods > 0
          for: 10m
          annotations: {summary: "New pods of {{ $labels.service }} wait for their routes"}
```

To collect the metrics with the Prometheus Operator:

```yaml
# values.yaml
podMonitor: {enabled: true}
```

## Metrics

On `:8080/metrics`. With two replicas, only the one at work has the metrics of services.

By `service`:

| Metric | Meaning |
|---|---|
| `autoroute_endpoints` | Method and path pairs published |
| `autoroute_skipped_operations` | Public operations that could not be published safely |
| `autoroute_pending_removals` | Operations gone from the document and still routed |
| `autoroute_removals_held` | 1 when too many operations disappeared at once |
| `autoroute_settling_changes` | Changes that open something, not applied yet |
| `autoroute_rolling_out` | 1 while several versions run side by side |
| `autoroute_pinned_endpoints` | Endpoints that go only to some versions |
| `autoroute_gated_pods` | Pods waiting for their routes |
| `autoroute_spec_up` | 1 when the last download of the document was usable |
| `autoroute_spec_last_success_timestamp_seconds` | When the document was last usable |
| `autoroute_rejected_routes` | Routes the gateway did not accept |
| `autoroute_policies` | Policies in use |
| `autoroute_rejected_policies` | Policies the gateway did not accept. New endpoints that need them stay closed |
| `autoroute_errors_total` | Cycles in which the cluster could not be updated |
| `autoroute_changes_total` | Cycles that changed at least one route |

Global:

| Metric | Meaning |
|---|---|
| `autoroute_config_up` | 0 when the configuration file is invalid and the previous one is in use |
| `autoroute_last_cycle_timestamp_seconds` | When the last cycle finished |
| `autoroute_cycle_duration_seconds` | How long cycles take |

Requests, latency and 401 or 429 answers are in the metrics of your gateway, which sees the traffic.

## Logs

JSON, one line per change. A problem is logged once, and again as `solved` when it is over. Every line has `service`, and warnings have
the reason in `detail`.

| Message | Meaning |
|---|---|
| `routes updated` | `added` and `removed` list the endpoints |
| `routes would change` | The same, with `mode: observe` |
| `several versions running`, `one version left` | A release is in progress, or over |
| `public operations not published` | `detail` says which and why |
| `document not usable, the routes stay as they are` | Download or parsing failed |
| `the gateway refused a route or a policy` | `detail` has the words of the gateway |
| `removals suspended` | More than `maxRemovalPercent` disappeared |
| `the document became more permissive, waiting for it to settle` | See [`settle`](rollouts.md#when-versions-are-not-visible) |
| `configuration is invalid, the previous one stays in use` | `detail` has the error |
| `update failed` | The Kubernetes API refused something |

## Health

`/healthz` fails when the cycle is stuck, and Kubernetes restarts the pod. `/readyz` fails until the first cycle is finished. A replica that waits for its turn passes both.
