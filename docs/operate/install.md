---
description: Install with Helm, run two replicas, upgrade, and uninstall without downtime.
---
# Install and upgrade

## Before you start

- A gateway that implements Gateway API and supports regular expressions in paths. Authentication, limits and CORS need
  Envoy Gateway 1.7.1 or later. See [compatibility](../reference/limits.md).
- A listener that accepts routes from the namespaces of your services.
- Network access from the controller to the **pods** of your services. A `NetworkPolicy` must allow it.

## Install

```yaml
# values.yaml
replicas: 2
config:
  mode: observe
  defaults:
    parentRefs: [{name: public, namespace: gateways, sectionName: https}]
    hostnames: [api.example.com]
  services:
    - name: orders
      namespace: shop
      port: 80
      spec: {path: /openapi.json}
```

```sh
helm install openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
  -n openapi-autoroute --create-namespace -f values.yaml
```

Give it a namespace of its own: its role can read the other `ConfigMap`s there. Read the log, then set `mode: enforce`.

::: tip Pin the version
Add `--version` in production. The available ones are in the
[releases](https://github.com/twoojoo/openapi-autoroute/releases).
:::

## One replica or two

Requests never go through the controller, so a second replica only shortens the time without one. A crash or an upgrade takes
seconds either way. When a node dies, Kubernetes waits about five minutes before it moves the pod. A second replica takes over in
about 20 seconds.

A release in those minutes, without the [readiness gate](rollouts.md#the-readiness-gate), reaches pods whose routes nobody
updates: a path that became private **stays reachable**. With the gate, new pods do not start at all.

Use two replicas in production, and always with the gate. One is enough elsewhere.

## Permissions

The chart grants only what your configuration needs:

| When | Permission, in the namespaces of your services |
|---|---|
| Always | Read and write `HTTPRoute`s |
| `rollout.byVersion` (default) | Read pods, ReplicaSets and EndpointSlices. Read and write Services. Create events |
| `rollout.readinessGate` | Write the status of pods |
| `denyPrefixes` | Read and write `HTTPRouteFilter`s |
| `auth`, `cors`, `rateLimits` | Read and write `SecurityPolicy` and `BackendTrafficPolicy` |
| `conflictCheck` (default) | List `HTTPRoute`s in the whole cluster. With authentication or CORS, also `SecurityPolicy` |

It never reads Secrets. The [security model](../reference/security.md#the-controller-itself) says what these permissions allow in the
wrong hands.

## Upgrade

```sh
helm upgrade openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
  -n openapi-autoroute -f values.yaml
```

A change of `config` alone does not restart anything: the file is read again at every cycle. Kubernetes can take more than a minute to
hand it to the pod. When you cannot wait, for example to close something:

```sh
kubectl -n openapi-autoroute rollout restart deploy/openapi-autoroute
```

The log shows what changed. Do not assume that a new rule is in force because `helm upgrade` has finished.

## Remove a service

Delete it from `services`. Its routes follow `defaults.removal`. The chart takes away the permissions for its namespace at the same
time, so list the namespace until the routes are gone:

```yaml
# values.yaml
rbac:
  extraNamespaces: [shop]
```

## Turn authentication off

Permission to write policies goes away with the last use of them. So first upgrade with `auth.enabled: false` while keeping
`rateLimits`, and remove `rateLimits` later. If some policies are left over, delete them by hand: without routes that use them they do
nothing.

## Uninstall

```sh
helm uninstall openapi-autoroute -n openapi-autoroute
```

**Routes and policies stay**, so nothing goes down. To remove them too:

```sh
kubectl delete httproute -A \
  -l app.kubernetes.io/managed-by=openapi-autoroute,autoroute.twoojoo.github.io/instance=openapi-autoroute
```

Delete the routes before the policies: a route without its policy is open.

## Several installations

Each release is an *instance*, with the name of the release unless you set `instance`. Instances ignore each other's routes. Do not
configure the same service in two of them.
