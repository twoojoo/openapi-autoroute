---
description: Set up Redis for Envoy Gateway and decide what happens when it fails.
---
# Redis and failures

Counters are shared by all the proxies of your gateway, so they live in Redis. Envoy Gateway talks to it, through its rate limit service.
openapi-autoroute never does.

## Set it up

Redis is not part of the chart. Use one you already run, and switch rate limits on in Envoy Gateway:

```yaml
# values of the Envoy Gateway chart
config:
  envoyGateway:
    rateLimit:
      backend:
        type: Redis
        redis: {url: "redis.infra.svc:6379"}
      timeout: 200ms
      failClosed: true
```

```sh
helm upgrade eg oci://docker.io/envoyproxy/gateway-helm --version v1.7.5 \
  -n envoy-gateway-system -f envoy-gateway-values.yaml --wait
kubectl -n envoy-gateway-system rollout restart deploy/envoy-gateway
```

The restart is needed: Envoy Gateway may not notice the change by itself.

Without this setup the gateway refuses the limits, and the log of openapi-autoroute says so (`enable Ratelimit in the EnvoyGateway config`):

| Endpoint | Until it is fixed |
|---|---|
| New | Stays closed |
| Already published, gets its first limit | Keeps working with its authentication, **without the limit** |
| Already limited, and you switch limits off in Envoy Gateway | Answers 500 |

## When Redis does not answer

::: danger The default lets everything through
If Redis or the rate limit service does not answer within the timeout, Envoy Gateway **does not count the request and lets it pass**.
The default timeout is 20 ms, which a busy cluster can exceed.
:::

| | `failClosed: false` (default) | `failClosed: true` |
|---|---|---|
| Redis is down | No limits | Endpoints with a limit answer 500 |
| Choose it when | Being reachable matters more | The limit protects something that would break, or costs money |

These are settings of Envoy Gateway, for all limits together. In both cases:

- raise `timeout`, for example to `200ms`;
- run Redis with a replica and automatic failover;
- watch it: openapi-autoroute cannot see that Redis is down.

## Is there a fallback in memory?

Not as a fallback. Envoy does not switch to local counters when the shared ones fail.

Envoy Gateway can apply local limits *next to* the shared ones. They count in the memory of each proxy, always, so with three proxies a
caller gets up to three times the local limit. openapi-autoroute does not generate them yet.
