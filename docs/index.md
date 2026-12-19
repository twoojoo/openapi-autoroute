---
layout: home
title: openapi-autoroute
titleTemplate: Your services describe their API. Your gateway follows.
hero:
  name: openapi-autoroute
  text: Your services describe their API. Your gateway follows.
  tagline: Mark an operation in the OpenAPI document and deploy. Its route, authentication and rate limit appear on your Kubernetes gateway.
  image: {src: /logo.svg, alt: ""}
  actions:
    - {theme: brand, text: Quick start, link: /guide/quick-start}
    - {theme: alt, text: How it works, link: /guide/how-it-works}
    - {theme: alt, text: Examples, link: /examples}
features:
  - title: Endpoint by endpoint
    details: Only marked operations are public, by method and path. An endpoint added for internal use stays internal.
    link: /publish/mark-operations
  - title: Authentication from the document
    details: The standard security field becomes a check on the gateway, with JWT, API keys, OIDC, Basic or your own service.
    link: /auth/
  - title: Rate limits per endpoint
    details: Named profiles, counted by user, address, header or in total. Counters in Redis.
    link: /limits/
  - title: Safe rolling updates
    details: New endpoints go only to new pods, removed ones only to old pods. Rollbacks work the same way.
    link: /operate/rollouts
  - title: Not a proxy
    details: It writes Gateway API objects and stays out of the way. If it stops, your routes keep working.
    link: /guide/how-it-works
  - title: Closed when in doubt
    details: An operation it cannot publish safely stays closed, and the log says why.
    link: /reference/security
---

## The whole idea

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders/{id}:
    get:
      x-autoroute-expose: true              # public
      x-autoroute-rate-limit: standard      # 100 requests a minute per user
      security: [{bearerAuth: [orders.read]}]   # with a token that has this scope
      parameters:
        - {name: id, in: path, required: true, schema: {type: string, format: uuid}}
  /orders/export:
    get: {}                                 # not marked: 404 from outside
```

Your service serves this document. openapi-autoroute reads it and keeps the gateway in step, release after release.
