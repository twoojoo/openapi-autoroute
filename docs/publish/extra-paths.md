---
description: Publish WebSockets and other paths missing from the document, and close everything else.
---
# Paths outside the document

## Publish a path the document does not have

WebSockets, server-sent events and static files are often missing from OpenAPI documents:

```yaml
# config.yaml
services:
  - name: orders
    extraPaths:
      - {type: PathPrefix, value: /socket.io}
      - {type: PathPrefix, value: /events, timeouts: {request: 0s}}
      - {type: Exact, value: /robots.txt}
```

`PathPrefix` is the default. They are published as written: none of the [checks for private paths](parameters.md)
apply, so keep prefixes narrow.

Where [authentication](../auth/index.md) is on, each one must say who may call it:

```yaml
# config.yaml
auth:
  oauth: {jwt: {issuer: https://id.example.com, jwks: {uri: https://id.example.com/jwks}}}
services:
  - name: orders
    auth: {enabled: true}
    extraPaths:
      - {value: /socket.io, auth: oauth, scopes: [live]}
      - {value: /events, auth: none}
```

::: tip
Open WebSockets survive route changes, and a request timeout does not cut them.
:::

## Close everything else

A path that is not published gives a 404, unless another route answers on the same host. Typically that is a frontend on `/`,
which then receives requests for `/orders/export`. Close the prefix:

```yaml
# config.yaml
services:
  - name: orders
    denyPrefixes: [/orders]      # 404 for whatever is not published under it
```

This needs Envoy Gateway. It compares the case exactly: `/ORDERS/x` is not under `/orders`, and goes to the frontend.

Are you replacing an old prefix route? Follow [this order](replace-a-prefix.md).
