---
description: What openapi-autoroute does, when it helps and when it does not.
---
# What it is

openapi-autoroute is a Kubernetes controller. It reads the OpenAPI documents your services already serve and
keeps [Gateway API](https://gateway-api.sigs.k8s.io) objects in sync with them.

<FlowDiagram />

It is **not a proxy**. Requests go from your gateway straight to your services. If openapi-autoroute stops, every
route and every check stays in place.

## The problem it solves

Most teams publish a service with one prefix route: everything under `/orders` goes to `orders`. That also
publishes the endpoint somebody adds next month for internal use.

The alternative, one route per endpoint written by hand, means a second list of endpoints in another repository.
It is out of date after a few releases.

The service already describes its endpoints in its OpenAPI document. openapi-autoroute uses that as the only list:

| | Prefix route | Routes by hand | openapi-autoroute |
|---|---|---|---|
| New internal endpoint | public by accident | private | private |
| New public endpoint | nothing to do | change two repositories | mark it, deploy |
| Removed endpoint | still routed | still routed until someone notices | route goes away |
| Who may call it | in every service | in another file | in the document, checked by the gateway |
| Rolling update | requests may hit a pod without the endpoint | same | each endpoint goes to pods that have it |

## When it fits

- Your services run in Kubernetes and serve an OpenAPI 3.x or Swagger 2.0 document.
- You use a gateway that implements Gateway API and supports regular expressions in paths.

Authentication, rate limits, CORS on the gateway and `denyPrefixes` need
[Envoy Gateway](https://gateway.envoyproxy.io). The rest works with any other. See
[compatibility](../reference/limits.md).

## When it does not

- **You need paths rewritten.** They are published as they are in the document.
- **Your document does not list every endpoint.** It can only protect what it can see. Read the
  [security model](../reference/security.md).

::: warning Early version
This is 0.x: the configuration may still change. Start with `mode: observe`, which only logs.
:::

Next: the [quick start](quick-start.md).
