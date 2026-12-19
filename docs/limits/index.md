---
description: Limit how often each endpoint can be called, by user, address or header.
---
# Rate limits

The configuration defines named profiles. Each operation picks one.

```yaml
# config.yaml
rateLimits:
  standard: {requests: 100, per: minute, by: user}
  export:
    limits:                                      # all of them apply
      - {requests: 2, per: second, by: ip}
      - {requests: 50, per: day, by: user}
defaults:
  rateLimit: standard                            # for operations that do not choose
```

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders:
    get:
      x-autoroute-expose: true                   # standard
  /orders/export:
    post:
      x-autoroute-expose: true
      x-autoroute-rate-limit: export
  /status:
    get:
      x-autoroute-expose: true
      x-autoroute-rate-limit: none
```

Over the limit, the gateway answers 429. Requests refused by [authentication](../auth/index.md) are not counted.

::: info Requirements
Envoy Gateway 1.7.1 or later with [Redis](redis.md), and a version of openapi-autoroute later than 0.1.0.
:::

## What is counted

| `by` | One counter for each |
|---|---|
| `user` | Caller, as identified by [authentication](../auth/index.md#what-your-service-receives) |
| `ip` | Client address |
| `header:X-Tenant` | Value of that header |
| `[user, "header:X-Tenant"]` | Combination, up to 4 |
| not set | Nothing: one counter for everybody |

- **No identity.** An operation that *chooses* a profile with `by: user`, but has nothing that identifies the caller, is not published. If
  it only inherits the default, its callers are counted by address.
- **No header.** Requests without the header share one counter, so leaving it out is no way around the limit.
- **A header can be forged.** Limit by a header only if something you trust sets it.
- **Behind a load balancer**, all requests may seem to come from one address. Set `clientIPDetection` in a
  [`ClientTrafficPolicy`](https://gateway.envoyproxy.io/docs/tasks/traffic/client-traffic-policy/).

`per` is `second`, `minute`, `hour`, `day`, `month` or `year`.

## One counter per endpoint, or shared

By default each endpoint has its own counters. To give callers one budget for the whole service:

```yaml
# config.yaml
rateLimits:
  quota: {scope: shared, requests: 10000, per: day, by: user}
defaults:
  rateLimit: quota
```

`shared` covers the endpoints of **one** service with that profile. Two services never share counters.

## Counters that last

A counter belongs to a route of the gateway. When an endpoint moves to another route, as in some releases, it starts from zero. That is
fine for a limit per minute, and not for one per day.

So with periods of an hour or longer, each endpoint gets a route of its own that never changes name. Set `stable` to decide yourself:

```yaml
# config.yaml
rateLimits:
  burst: {requests: 20, per: minute, by: user, stable: true}
  rough: {requests: 1000, per: hour, by: ip, stable: false}
```

It costs one route per endpoint: 420 of them took about 30 seconds to go live in [our tests](../operate/performance.md).

::: details One exception
While a release that adds an endpoint, or changes who may call it, has old and new pods side by side, that endpoint can be counted
apart. A caller may then get up to the whole limit once more.
:::

## Change a limit

Change the profile in the configuration. It applies at the next cycle, without a release.

To set a limit that documents cannot change, use a [rule](../auth/rules.md).

[All fields](../reference/configuration.md#rate-limits)
