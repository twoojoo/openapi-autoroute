---
description: The values of the Helm chart.
---
# Helm values

```sh
helm show values oci://ghcr.io/twoojoo/charts/openapi-autoroute
```

| Value | Default | Meaning |
|---|---|---|
| `config` | required | The [configuration file](configuration.md) |
| `instance` | name of the release | Separates several installations in one cluster |
| `replicas` | `1` | One works, the others wait. [Use 2 in production](../operate/install.md#one-replica-or-two) |
| `podDisruptionBudget.enabled` | `true` | With 2 or more replicas, node maintenance stops one at a time |
| `image.repository` | `ghcr.io/twoojoo/openapi-autoroute` | |
| `image.tag` | version of the chart | |
| `image.pullPolicy` | `IfNotPresent` | |
| `imagePullSecrets` | `[]` | |
| `rbac.extraNamespaces` | `[]` | Namespaces of [services you removed](../operate/install.md#remove-a-service), until their routes are gone |
| `serviceAccount.annotations` | `{}` | |
| `resources` | 10m CPU, 32Mi; limit 128Mi | |
| `podAnnotations`, `podLabels` | `{}` | |
| `nodeSelector`, `tolerations`, `affinity` | | |
| `topologySpreadConstraints` | different nodes | By default replicas prefer different nodes |
| `podMonitor.enabled` | `false` | For the Prometheus Operator |
| `podMonitor.labels` | `{}` | |
