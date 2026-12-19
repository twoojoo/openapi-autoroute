---
description: What openapi-autoroute protects from, what it cannot know, and what it needs from the gateway.
---
# Security model

openapi-autoroute decides which paths of your services the gateway forwards. It reduces what is
reachable. On Envoy Gateway it can also ask who is calling, with the
[policies](../auth/index.md) your documents and configuration describe.

## Who can make something public

Anyone who can change the document a service serves, or the configuration. With `expose: marked`
this takes an explicit `x-autoroute-expose: true`. With `expose: all` every new operation is public as soon
as it is deployed. `exclude` always wins over the document, so platform teams can set limits that
application teams cannot lift.

## Private paths matched by a public parameter

A gateway matches `/orders/{id}` with a regular expression, and `/orders/export` matches it too.
For every public operation the controller looks for private operations, with the same method, that
the same request could reach, and removes their names from the expression. In that segment it also
refuses:

- other letter cases (`/orders/Export`), because some frameworks ignore case;
- `%`, because the service would decode `%65xport` after the gateway let it through;
- `;`, because some frameworks drop what follows it;
- the word followed by a dot (`export.json`), because some frameworks treat it as a format.

So identifiers containing `%` or `;` do not work in a parameter that has private siblings. Give the
parameter a format, and the restriction disappears.

If the private path cannot be excluded exactly (it overlaps on several parameters, has the same
shape, or the expression would exceed the 1024 characters Gateway API allows) the public operation
is **not published**, and the reason is logged.

During a rollout the private paths of **every** running version are excluded, until its last pod is gone.
A path that becomes private closes when the first pod that says so is ready. The controller normally
reads the document before that, but only the [readiness gate](../operate/rollouts.md#the-readiness-gate)
guarantees it.

When versions are not visible, a private operation that leaves the document keeps being excluded for
the removal grace period, because old pods may still serve it. While old and new pods answer in turn, whatever restricts access applies at the first document that
says so. Whatever widens it waits for `settle`, and starts again if an old document shows up. Set it
longer than your slowest rollout. Two cases do not wait: operations never seen before, and changes of
the configuration.

The same goes for endpoints with different authentication: an open `/orders/{id}` does not match
`/orders/Export` when `/orders/export` wants a token. `rules` are fenced in the same way.

## What it cannot know

- **Endpoints missing from the document.** If `/orders/debug` exists but is not documented, a public
  `/orders/{id}` reaches it. List it in `exclude`, or give the parameter a format:
  `strict: true` requires one for every published parameter.
- **`extraPaths`** are published as written, without any of the checks above.
- **Routes managed by others.** A prefix route to the same service makes the filter pointless. The
  controller warns about those it finds, if `conflictCheck` is on.
- **Other routes on the same host.** A path that is not published falls through to them, for example
  to a frontend on `/`. `denyPrefixes` closes it with a 404. It compares the case exactly: `/API/x`
  is not under `/api`, and reaches the frontend, not your service.
- **Other ways in**, such as a `LoadBalancer` service or another ingress.

## Authentication and limits

- **A policy deleted by hand opens its routes** until the controller writes it again: less than half a second in our tests, and
  as long as the controller is stopped. Do not give people permission to delete them.
- **Rate limits let requests through** when Redis does not answer, unless Envoy Gateway has
  [`failClosed: true`](../limits/redis.md#when-redis-does-not-answer).
- **An external authorization service must set its `userHeader`** on every 200, or the value sent by the caller gets through.
- **A `SecurityPolicy` on the whole `Gateway`** does not apply to routes that have their own. The controller warns when it finds one.
- **Inside the cluster** nothing is checked: pods can call your services directly.

## Expected from the gateway

Path normalisation must be on: `/orders/x/../export` has to be resolved before matching. Envoy
Gateway does it by default.

Escaped slashes (`%2F`) must be rejected or decoded before matching. Otherwise, if your service
decodes them before routing, `/orders/1%2Fsecret` would pass as an `/orders/{id}`. Envoy Gateway
redirects them to the decoded path by default.

The end-to-end test covers both on Envoy Gateway. Check them on any other gateway.

## The controller itself

- It only writes `HTTPRoute`s carrying its own labels, in the namespaces of the configured services,
  an Envoy Gateway `HTTPRouteFilter` next to each `denyPrefixes` route, and `ConfigMap`s and a `Lease`
  in its own namespace.
- With `rollout.byVersion` (the default) it also reads pods, ReplicaSets and EndpointSlices, creates events, and
  creates, changes and deletes `Service`s in the namespaces of the configured services. **Kubernetes roles
  cannot limit this to the temporary Services**: the code refuses to touch those without its own labels,
  but somebody who takes over the controller could redirect traffic inside those namespaces. Set it to
  `false` for all services, and the chart does not grant these permissions.
- With `rollout.readinessGate` it writes the status of pods in those namespaces.
- With `auth`, `cors` or `rateLimits` it writes `SecurityPolicy` and `BackendTrafficPolicy` objects in those
  namespaces. It never reads Secrets. Kubernetes roles cannot limit this to its own objects either.
- The role lets it read the other `ConfigMap`s of its namespace: give it a namespace of its own.
- Documents are limited to 20 MiB. Redirects to other hosts and external `$ref`s are refused.
- Documents are downloaded without credentials. If yours must not be public, serve it only inside
  the cluster: the document itself is not routed unless you expose it.

## Report a vulnerability

See [SECURITY.md](https://github.com/twoojoo/openapi-autoroute/blob/main/SECURITY.md). Please do not open a public issue.
