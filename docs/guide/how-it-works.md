---
description: The cycle of openapi-autoroute, what it writes and what happens when something fails.
---
# How it works

<FlowDiagram />

Every `interval` (30 seconds by default), and at once when pods or Services change, the controller:

1. **Reads** the document of each service, from the pods of every running version.
2. **Decides** what may be public, who may call it and how often. The document and the configuration both count.
3. **Writes** what changed: `HTTPRoute`s and, on Envoy Gateway, `SecurityPolicy` and `BackendTrafficPolicy` objects.
4. **Cleans up** what is no longer needed, once the gateway has taken in the new objects.

When nothing changed it writes nothing.

## Who decides what

| The document, owned by the application team | The configuration, owned by the platform team |
|---|---|
| Which operations are public | Which services, gateways and host names |
| Which scheme and scopes each one asks for | How each scheme is checked: issuer, keys, Secrets |
| Which rate limit profile it uses | What each profile means |
| | What no document can override: `exclude` and [`rules`](../auth/rules.md) |

## The order matters

An endpoint never goes live before what protects it:

1. The policies are written, with a route that matches only an unused path.
2. The controller waits until the gateway has accepted them.
3. Only then the endpoint joins that route.

If the gateway refuses a policy, for example because a Secret is missing, a new endpoint stays closed. An
endpoint that was open with laxer authentication is closed too. If only a [rate limit](../limits/redis.md) is refused, an endpoint that was
already published keeps working without it.

## What happens when

| Event | Effect |
|---|---|
| New public operation | Routed to the pods that have it, as soon as one is ready |
| Operation gone from the document | Removed according to [`removal`](../publish/removals.md) |
| Private operation becomes public | Routed to the new pods |
| Operation still there but no longer public | Closed at the first ready pod that says so |
| Operation excluded in the configuration | Removed at the next cycle |
| Document unreachable, broken or empty | Routes stay as they are |
| Configuration file broken | The previous one stays in use |
| Service removed from the configuration | Its routes follow `defaults.removal` |
| Two services claim the same method, path and host | The first in the file wins, the other is reported |
| Controller stopped or uninstalled | Routes and policies stay |

Rolling updates have [their own page](../operate/rollouts.md).
