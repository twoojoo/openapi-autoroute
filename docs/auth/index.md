---
description: Turn the security field of your OpenAPI documents into checks on Envoy Gateway.
---
# Authentication

The gateway can check who is calling before your service sees the request. The **document** says what each operation needs, and
the **configuration** says how that is checked.

::: code-group

```yaml [openapi.yaml]
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
components:
  securitySchemes:
    bearerAuth: {type: http, scheme: bearer}
security: [{bearerAuth: []}]                  # unless an operation says otherwise
paths:
  /orders:
    get: {x-autoroute-expose: true}           # a token
  /orders/{id}:
    delete:
      x-autoroute-expose: true
      security: [{bearerAuth: [orders.write]}]   # a token with this scope
  /status:
    get: {x-autoroute-expose: true, security: []}   # anyone
```

```yaml [config.yaml]
auth:                                         # providers, by name
  oauth:
    jwt:
      issuer: https://id.example.com
      jwks: {uri: https://id.example.com/jwks, cache: 1h}
defaults:
  auth:
    enabled: true
    schemes: {bearerAuth: oauth}              # name in the document: provider
```

:::

`schemes` is not needed for a scheme with the same name as its provider.

::: info Requirements
Envoy Gateway 1.7.1 or later, and a version of openapi-autoroute later than 0.1.0.
:::

## Choose a provider

| Provider | Callers | They send |
|---|---|---|
| [`jwt`](jwt.md) | Apps and services with an identity provider | `Authorization: Bearer …` |
| [`apiKey`](api-keys.md) | Partners and scripts | `X-API-Key: …` |
| [`external`](external.md) | Anything your own service can decide | whatever it wants |
| [`oidc`](oidc.md) | People with a browser | nothing: they are sent to a login page |
| [`basic`](basic.md) | Internal tools | user and password |

## Closed unless you say otherwise

With `auth.enabled`, these operations are **not published**, and `plan` and the log say why:

- no `security` anywhere, and no rule: write `security: []` if it really is for everybody;
- a scheme that is not a provider;
- something the gateway cannot check, such as scopes on an API key.

Existing public operations close too when you turn it on. Run [`plan`](../reference/cli.md#plan) first:

```console
$ openapi-autoroute plan --config config.yaml --spec orders=openapi.json
orders (namespace shop): 2 matches in 2 routes, 1 not published
  GET      /orders   Exact  jwt oauth
  OPTIONS  /orders   Exact  open
  SKIPPED  GET /old  the document does not say who may call it: add security, or x-autoroute-auth: none
```

## Combine providers

Several names in **one** item are all required:

```yaml
security: [{bearerAuth: [], partnerKey: []}]     # a token and a key
```

Several items are alternatives, which work only between `jwt` providers:

```yaml
security: [{customers: []}, {employees: []}]     # a token from either issuer
```

Not supported, so not published: alternatives of different kinds ("a token or an API key"), optional authentication (`{}` next
to others), `oidc` with anything else, two providers that read the `Authorization` header.

## When the document says something else

Sometimes `security` describes what the *service* checks and you want the gateway to ask for something different.
[`x-autoroute-auth`](../reference/document.md#x-autoroute-auth) wins over it, and takes provider names:

```yaml
x-autoroute-auth: none                               # nothing on the gateway
x-autoroute-auth: partners                           # this provider
x-autoroute-auth: {use: oauth, scopes: [orders.read]}
x-autoroute-auth: {use: [oauth, partners]}           # both
```

## What your service receives

| Header | With | Content |
|---|---|---|
| `X-Autoroute-User` | `jwt` | The claim named in `userClaim`, `sub` by default |
| `X-Autoroute-Client` | `apiKey` | The name of the client |
| `X-Autoroute-Login` | `basic` | The user name |
| your `userHeader` | `external` | What your service answered |

A caller cannot forge the first three. The gateway overwrites or removes them on every route of a service with authentication.

::: warning Only through the gateway
A pod inside the cluster can call your service directly and send any header. Use a `NetworkPolicy` if that matters.
:::

## When rules change

Stricter authentication applies at the first ready pod that asks for it. Looser or different authentication waits until the old
pods are gone, because they count on the gateway. See [rolling updates](../operate/rollouts.md).

When an endpoint with `jwt` is published or moves to another route, the gateway may answer 403 to valid tokens for a moment, up
to 0.2 seconds in our tests: Envoy can receive a route just before the settings for its tokens. Nothing is open meanwhile.

::: danger Do not delete policies by hand
A route whose `SecurityPolicy` is deleted is **open** until the controller writes the policy again. That took less than half a
second in our tests, and lasts as long as the controller is stopped. Do not give people permission to delete them.
:::
