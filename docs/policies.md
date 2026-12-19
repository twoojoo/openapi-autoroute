# Authentication and rate limits

The gateway can check who calls an endpoint and how often, before your service sees the request. The
document says what each endpoint needs, the configuration says how that is checked. openapi-autoroute
writes the `SecurityPolicy` and `BackendTrafficPolicy` objects of
[Envoy Gateway](https://gateway.envoyproxy.io) next to the routes.

Needs Envoy Gateway 1.7 or later, tested on 1.7.5 and 1.10.1. Version 1.7.0 accepts only the first
API key of a Secret: use 1.7.1 or later. Without `auth`, `rateLimits` or `cors` in the configuration
nothing changes, neither routes nor permissions.

## In the document

```yaml
components:
  securitySchemes:
    bearerAuth: {type: http, scheme: bearer}
security: [{bearerAuth: []}]               # for every operation that does not say otherwise
paths:
  /orders/{id}:
    get:
      x-autoroute-expose: true
      security: [{bearerAuth: [orders.read]}]   # a token with this scope
      x-autoroute-rate-limit: standard
  /status:
    get:
      x-autoroute-expose: true
      security: []                         # anyone
```

| Field | Meaning |
|---|---|
| `security` | The standard field. Names are providers of the configuration, directly or through `auth.schemes` |
| `x-autoroute-auth` | Wins over `security`, when the gateway must ask something else: `none`, a provider, or `{use: [a, b], scopes: [...]}` to ask for both |
| `x-autoroute-rate-limit` | A profile of the configuration, or `none` |

With authentication on, an operation that does not say who may call it is **not published**, and so is
one that asks for something the gateway cannot check. The log and `plan` say why.

Several entries in one `security` item are all required. Several items are alternatives, which work
only between `jwt` providers: "a token or an API key" is refused, as is optional authentication.

## In the configuration

```yaml
auth:                                      # providers, by name
  oauth:
    jwt:
      issuer: https://id.example.com
      audiences: [shop]
      jwks: {uri: https://id.example.com/jwks, cache: 1h}
  partners: {apiKey: {secrets: [{name: partners}], header: X-API-Key}}
  checker: {external: {service: {name: authz, port: 80}, path: /check, userHeader: X-User}}
  login: {oidc: {issuer: https://id.example.com, clientID: shop, clientSecret: {name: oidc}}}
  staff: {basic: {secret: {name: staff}}}

rateLimits:                                # profiles, by name
  standard: {requests: 100, per: minute, by: user}
  export:
    scope: shared
    limits:
      - {requests: 2, per: second, by: ip}
      - {requests: 1000, per: day, by: user}

defaults:
  auth: {enabled: true, schemes: {bearerAuth: oauth}}
  rateLimit: standard
services:
  - name: orders
    # ...
    rules:
      - {path: /admin/**, auth: oauth, scopes: [admin], rateLimit: export}
```

### Providers

| Kind | Caller sends | Secret |
|---|---|---|
| `jwt` | A token in `Authorization: Bearer`, or in `header`, `cookie` or `query`. `claims` asks for values: `{name: role, values: [admin]}` | none |
| `apiKey` | A key in `header` (default `X-API-Key`), `cookie` or `query` | One entry per client: its name, and its key |
| `external` | Whatever your service wants. Any answer but 200 stops the request. `protocol`: `http` or `grpc` | none |
| `oidc` | A browser, sent to the login page and back | `client-secret` |
| `basic` | User and password | `.htpasswd`, with `{SHA}` hashes only |

Secrets live in the namespace of the service. The controller only names them and has no permission to
read them.

Only `jwt` checks scopes. `oidc` cannot be combined with others. Its `callbackPath`
(`/oauth2/{service}/callback`) and `logoutPath` are published by themselves: register the first one with
your provider. Set `authorizationEndpoint` and `tokenEndpoint` if the issuer has no discovery document.

### Rate limits

`by` says what is counted: `user`, `ip`, `header:NAME`, several of them together, or nothing for one
counter for everybody. Requests without the header share a counter of their own. Requests refused by
authentication are not counted.

- `scope: endpoint` (default): each endpoint has its counters. `shared`: one set for all endpoints
  of the service with that profile.
- `stable`: counters survive changes of the routes and releases. On by itself only for `hour` and longer,
  because it costs one route per endpoint: 420 of them take about 30 seconds to go live. Otherwise counters
  start again when the route of an endpoint changes. One exception: while a release that adds an
  endpoint, or changes who may call it, has old and new pods side by side, that endpoint can be counted apart. A
  caller may then get up to the whole limit once more.
- `by: user` needs a provider that tells who is calling. An anonymous endpoint cannot ask for it. When
  it only inherits the profile from `rateLimit`, it is counted by address.

Counters need Redis, and rate limits switched on in Envoy Gateway:

```yaml
# values of the Envoy Gateway chart
config:
  envoyGateway:
    rateLimit:
      backend: {type: Redis, redis: {url: redis.infra.svc:6379}}
      timeout: 200ms     # the default is 20ms
      failClosed: true   # the default lets requests through when the limit cannot be checked
```

**By default Envoy Gateway does not count a request when Redis or its rate limit service does not answer
within the timeout.** Choose what you want with those two settings. `by: ip` needs the real address of the
client: behind a load balancer, set `clientIPDetection` in a `ClientTrafficPolicy`.

### Rules

`rules` are demands of the platform, which a document can add to but not lift. A rule covers `path`
(with `*` and `**`) and optionally `methods`.

- `auth` is added to what the document asks. An operation that asks nothing gets exactly that. Where
  the document offers alternatives, only the one of the rule is left.
- `rateLimit` replaces the one of the document. The first matching rule wins.

### CORS

Without `cors`, preflights and headers are up to your service: `OPTIONS` requests reach it without
authentication. But a browser cannot read a 401 or 429 that comes from the gateway. With
`cors: {origins: [...], methods, headers, exposeHeaders, maxAge, credentials}` the gateway answers
preflights and adds the headers to its own errors too.

## What your service receives

| Header | From |
|---|---|
| `X-Autoroute-User` | `jwt`: the claim in `userClaim`, `sub` by default |
| `X-Autoroute-Client` | `apiKey`: the name of the key |
| `X-Autoroute-Login` | `basic`: the user |
| your `userHeader` | `external` |

A caller cannot forge the first three: the gateway overwrites or removes them on every route of a service
with authentication. Your external service must set its `userHeader` on **every** 200, or the value
sent by the caller gets through. API keys are removed from the request unless `forward: true`.

## When things change

- An endpoint is published only after the gateway has accepted its policies.
- A policy it refuses, for example because a Secret is missing, keeps new endpoints closed, and closes
  an endpoint that was open with laxer rules. See `autoroute_rejected_policies`.
- Stricter authentication applies with the first ready pod that asks for it. Looser or different
  authentication waits until the old pods are gone, because they count on the gateway. When versions are not
  visible it waits for `settle`.
- When an endpoint with `jwt` is published or moves to another route, the gateway may answer 403 to valid tokens for a
  moment, up to 0.2 s in our tests: Envoy can receive a route just before the settings for its tokens. Nothing is open meanwhile.
- Changes of limits apply at once.
- **Deleting a policy by hand opens its routes** until the controller writes it again: in our tests less
  than half a second, but as long as it takes if the controller is stopped. Do not give people permission to delete them.

A `SecurityPolicy` on the whole `Gateway` does not apply to routes that have their own. The controller
warns when it finds one. A `BackendTrafficPolicy` on the gateway is merged.

## Limits

- No alternatives between different kinds of authentication, no limits without Redis, no
  requests that count more than others.
- At most 4 `jwt` alternatives and 16 scopes per endpoint.
- Every endpoint with a `jwt` policy downloads the keys by itself on Envoy Gateway 1.7: set
  `jwks.cache` to an hour or more.
- To remove authentication from the whole configuration, first upgrade with `auth.enabled: false` while
  keeping `rateLimits`, or delete the leftover policies by hand: the chart takes the permission away together
  with the last use. Leftovers do nothing.
