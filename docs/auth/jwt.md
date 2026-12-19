---
description: Check JSON Web Tokens, scopes and claims on the gateway.
---
# JWT

For callers that already have a token from an identity provider such as Keycloak, Auth0, Entra ID or Zitadel.

```yaml
# config.yaml
auth:
  oauth:
    jwt:
      issuer: https://id.example.com
      audiences: [shop]
      jwks: {uri: https://id.example.com/jwks, cache: 1h}
defaults:
  auth: {enabled: true, schemes: {bearerAuth: oauth}}
```

The gateway checks the signature, the dates, the issuer and the audience. The two addresses are `issuer` and `jwks_uri` in
`/.well-known/openid-configuration` of your provider.

| Answer | Reason |
|---|---|
| 401 | No token, expired, or not from this issuer |
| 403 | Valid token without the scope or the claim |

## Scopes

They come from the operation:

```yaml
security: [{bearerAuth: [orders.read, orders.export]}]     # both
```

Only `jwt` can check scopes. At most 16 per operation.

## Claims

Every token of the provider needs these, whatever the operation says:

```yaml
# config.yaml
auth:
  staff:
    jwt:
      issuer: https://id.example.com
      jwks: {uri: https://id.example.com/jwks}
      claims:
        - {name: role, values: [admin, support]}              # one of these
        - {name: groups, values: [employees], array: true}    # the claim is a list
```

To ask for a role on some paths only, define a second provider with the claim and use it in a [rule](rules.md) or with
`x-autoroute-auth`.

## Tokens from several issuers

```yaml
# config.yaml
auth:
  customers: {jwt: {issuer: https://login.example.com, jwks: {uri: https://login.example.com/jwks}}}
  employees: {jwt: {issuer: https://sso.example.com, jwks: {uri: https://sso.example.com/jwks}}}
defaults:
  auth: {enabled: true}
```

```yaml
security: [{customers: []}, {employees: [orders.read]}]     # either, up to 4
```

## Token somewhere else

By default the token is in `Authorization: Bearer`. Set at most one of these:

```yaml
# config.yaml
auth:
  session:
    jwt:
      issuer: https://id.example.com
      jwks: {uri: https://id.example.com/jwks}
      cookie: session        # or header: X-Token, or query: access_token
```

A token in the address ends up in logs. Use `query` only when there is no other way, such as a WebSocket from a browser.

## Keys without a network call

```yaml
# config.yaml
auth:
  offline:
    jwt:
      issuer: https://id.example.com
      jwks: {configMap: id-keys}      # key "jwks", in the namespace of the service
```

::: tip Set a long cache
On Envoy Gateway 1.7 every endpoint downloads the keys by itself. With many endpoints, set `jwks.cache` to an hour or more.
:::

[All fields](../reference/configuration.md#jwt)
