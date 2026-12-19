---
description: Authentication and rate limits by path that no OpenAPI document can lift.
---
# Platform rules

Documents belong to application teams. `rules` let the platform team ask for more, by path, whatever the document says:

```yaml
# config.yaml
auth:
  oauth: {jwt: {issuer: https://id.example.com, jwks: {uri: https://id.example.com/jwks}}}
rateLimits:
  strict: {requests: 10, per: minute, by: user}
services:
  - name: orders
    auth: {enabled: true, schemes: {bearerAuth: oauth}}
    rules:
      - {path: /admin/**, auth: oauth, scopes: [admin], rateLimit: strict}
      - {path: /orders/*, methods: [DELETE], auth: oauth, scopes: [orders.delete]}
```

`path` is written as in [`exclude`](../publish/mark-operations.md#keep-something-private-for-good): `*` is one segment, `**` is
everything after. Without `methods`, all of them.

## How they combine

| The document says | The rule says | The result |
|---|---|---|
| nothing | `oauth`, scope `admin` | a token with `admin` |
| open to everybody | `oauth` | a token |
| `oauth`, scope `read` | `oauth`, scope `admin` | a token with both scopes |
| an API key | `oauth` | both the key and a token |
| `oauth` or `employees` | `oauth` | only `oauth` |
| profile `generous` | `rateLimit: strict` | `strict` |

Authentication adds up over all the rules that match. For `rateLimit`, the first one that matches wins.

If the two cannot be combined, the operation is not published.

## A parameter is no way around

If a rule covers `/orders/export`, a public `/orders/{id}` outside the rule does not match `/orders/export`. It works as for
[private paths](../publish/parameters.md).

A service can use rules alone: a document that does not mention `security` is fine for the paths a rule covers.
