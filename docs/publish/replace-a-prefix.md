---
description: Move a running service from one prefix route to endpoint routes without downtime.
---
# Replace a prefix route

Your service is public today through something like this:

```yaml
rules:
  - matches: [{path: {type: PathPrefix, value: /orders}}]
    backendRefs: [{name: orders, port: 80}]
```

You can move without downtime, because more specific routes win over a prefix.

## 1. Observe

Mark the operations that clients use and install with `mode: observe`. Compare the `routes would change` line with the
paths in the access log of your gateway.

Operations that cannot be published are listed under `public operations not published`, with the reason.

## 2. Enforce

Switch to `mode: enforce`. The old prefix still serves whatever you missed, so nothing changes for clients.

openapi-autoroute warns that another route sends the whole prefix to the same service. This is expected until the next step.

## 3. Remove the prefix route

From now on only published operations are reachable. To go back, put the prefix route back.

## 4. Close the rest

Only if something else answers on the same host, such as a frontend on `/`:

```yaml
# config.yaml
services:
  - name: orders
    denyPrefixes: [/orders]
```

::: warning Not before step 3
With both the old route and `denyPrefixes`, there are two equal prefixes. The older one wins, and openapi-autoroute reports it.
:::

## Authentication comes last

Turn on [authentication](../auth/index.md) after the routes are in place. While the old prefix route exists, it bypasses every check.
