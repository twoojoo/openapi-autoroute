---
description: Complete configurations to start from.
outline: 2
---
# Complete configurations

Each is a whole [configuration file](reference/configuration.md). In the Helm chart it goes under `config`. They are all in
[`examples/`](https://github.com/twoojoo/openapi-autoroute/tree/main/examples), and the tests of the project check them.

## A few services, routes only

<<< @/../examples/small-team.yaml

## A public API

Customers with tokens, partners with keys, employees on the admin paths.

<<< @/../examples/public-api.yaml

An operation for customers and one for partners:

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders:
    get:
      x-autoroute-expose: true
      security: [{bearerAuth: [orders.read]}]
  /orders/import:
    post:
      x-autoroute-expose: true
      x-autoroute-rate-limit: bulk
      security: [{partnerKey: []}]
```

`rollout.readinessGate` also needs a [change in the Deployments](operate/rollouts.md#the-readiness-gate).

## Internal tools

People log in with a browser, scripts use a password.

<<< @/../examples/backoffice.yaml

## Moving from a prefix route

With a frontend on the same host, after [the old route is gone](publish/replace-a-prefix.md).

<<< @/../examples/config.yaml
