---
description: Supported versions, and what openapi-autoroute does not do.
---
# Compatibility and limits

## Gateways

| Feature | Envoy Gateway | Other Gateway API implementations |
|---|---|---|
| Routes, rolling updates, removals | yes | if they support `RegularExpression` in paths |
| `denyPrefixes` | yes | no |
| Authentication, rate limits, gateway CORS | 1.7.1 or later | no |

End-to-end tests run on Envoy Gateway 1.7 and 1.10. On another gateway, check what the [security model](security.md#expected-from-the-gateway)
expects from it.

Envoy Gateway 1.7.0 works for routes, but accepts only the first API key of a Secret.

## What it does not do

**Routes**
- Rewrite paths. They are published as they are in the document.
- Read `servers`, or follow `$ref`s to other files.
- Publish greedy parameters (`{path*}`), or `HEAD` unless it is documented.
- Tell versions apart by the content of requests. Same path with a different body goes to any version.

**Authentication**
- Alternatives of different kinds, such as a token or an API key.
- Optional authentication.
- Scopes on anything but JWT.
- More than 4 alternatives or 16 scopes per operation.

**Rate limits**
- Limits without Redis.
- Requests that count more than others.
- Budgets shared between services.

## Similar projects

- [openapi-route-definition-locator](https://github.com/jbretsch/openapi-route-definition-locator) builds Spring Cloud Gateway routes from the
  documents of the services behind it.
- [kuadrantctl](https://github.com/Kuadrant/kuadrantctl) generates an `HTTPRoute` from one document, as a command.
