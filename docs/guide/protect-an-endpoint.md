---
description: Ask for an API key on one endpoint and leave another open, then add a rate limit.
---
# Protect an endpoint

This continues the [quick start](quick-start.md). `/orders/{id}` will ask for an API key, and `/status` will stay open.

::: info Requirements
Envoy Gateway 1.7.1 or later, and a version of openapi-autoroute later than 0.1.0.
:::

## 1. Create a key

A Secret holds one entry per client: its name, and its key. It lives in the namespace of the service.

```sh
kubectl -n shop create secret generic partners --from-literal=acme=change-me
```

## 2. Say how to check it

The document already says *what* each endpoint needs: `/orders/{id}` wants `partnerKey`, `/status` wants nothing
(`security: []`). The configuration says *how* to check `partnerKey`:

<<< @/../examples/quickstart/values-auth.yaml{2-6,10}

```sh
helm upgrade openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
  -n openapi-autoroute -f examples/quickstart/values-auth.yaml --wait
kubectl -n openapi-autoroute rollout restart deploy/openapi-autoroute
kubectl -n openapi-autoroute rollout status deploy/openapi-autoroute
```

## 3. Try it

Give the gateway a few seconds.

```console
$ curl -o /dev/null -sw '%{http_code}\n' -H 'Host: api.example.com' localhost:8888/orders/42
401
$ curl -H 'Host: api.example.com' -H 'X-API-Key: change-me' localhost:8888/orders/42
orders answered /orders/42
$ curl -H 'Host: api.example.com' localhost:8888/status
orders answered /status
```

The gateway did the check. Your service receives the name of the client in `X-Autoroute-Client`, here `acme`, and
never sees the key.

::: tip With authentication on, silence means closed
An operation with no `security` at all is **not published**. Write `security: []` for what is open to everybody, so
that nothing is open because somebody forgot.
:::

## 4. Add a rate limit

Limits need Redis. Once it is [set up](../limits/redis.md), name a profile and use it by default:

```yaml
# config.yaml
auth:
  partnerKey: {apiKey: {secrets: [{name: partners}], header: X-API-Key}}
rateLimits:
  standard: {requests: 100, per: minute, by: user}
defaults:
  auth: {enabled: true}
  rateLimit: standard
```

Each client gets 100 requests a minute on each endpoint, then a 429. An endpoint can choose another profile with
[`x-autoroute-rate-limit`](../reference/document.md#x-autoroute-rate-limit).

## Next

- [All the ways to authenticate](../auth/index.md)
- [Rules that a document cannot lift](../auth/rules.md)
