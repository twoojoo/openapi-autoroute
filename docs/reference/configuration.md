---
description: Every field of the configuration file, with defaults.
---
# Configuration

One YAML file, read again at every cycle ([how soon](../operate/install.md#upgrade) a change arrives). If it is broken, the previous one stays in use. Unknown fields are errors. In the Helm chart it
goes under [`config`](helm.md).

Durations are written as `30s`, `5m` or `1h`.

## Top level

| Key | Default | Meaning |
|---|---|---|
| `interval` | `30s` | Time between cycles, at least `1s` |
| `timeout` | `10s` | Limit for downloading a document |
| `mode` | `enforce` | `observe` logs the changes and writes nothing |
| `conflictCheck` | `true` | Warn when someone else's route already sends a whole prefix to the same service. Needs to list all `HTTPRoute`s |
| `auth` | | [Providers](#providers), by name. Envoy Gateway only |
| `rateLimits` | | [Profiles](#rate-limits), by name. Envoy Gateway only |
| `defaults` | | [Settings](#settings) for every service |
| `services` | required | The [services](#services) |

## Settings

Under `defaults`, or in a service to override them.

| Key | Default | Meaning |
|---|---|---|
| `parentRefs` | required | Gateways: `name`, `namespace`, `sectionName` |
| `hostnames` | required | Public host names |
| `expose` | `marked` | `marked`: only `x-autoroute-expose: true`. `all`: everything except `x-autoroute-expose: false` |
| `strict` | `false` | Do not publish operations with a [parameter](../publish/parameters.md) of unknown format |
| `paramPatterns` | | What path parameters contain, by name: `{"*Id": uuid}`. Values: `uuid`, `integer`, `number`, `date`, `boolean`, `any` |
| `preflight` | `true` | Also route `OPTIONS` on public paths |
| `timeouts.request` | gateway | Whole time a request may take. `0s` is no limit |
| `removal.policy` | `drain` | [When an operation leaves the document](../publish/removals.md): `drain`, `immediate`, `delayed`, `manual` |
| `removal.after` | `5m` | Grace period for `delayed`, and for `drain` when versions are not visible |
| `maxRemovalPercent` | `50` | If more than this share would go at once, nothing goes until you confirm. Up to 5 removals are always allowed |
| `rollout.byVersion` | `true` | Read the document of each running version and [route by version](../operate/rollouts.md) |
| `rollout.readinessGate` | `false` | Open the [readiness gate](../operate/rollouts.md#the-readiness-gate) of pods that have one |
| `settle` | `5m` | How long the document must keep showing something more permissive before it is believed. At least 3 reads in a row. Only used when [versions are not visible](../operate/rollouts.md#when-versions-are-not-visible) |
| `auth.enabled` | `false` | Turn [authentication](../auth/index.md) on |
| `auth.schemes` | | Security schemes of the document, and the provider of each. Added to those of `defaults` |
| `rateLimit` | | Profile for operations that do not choose one, or `none` |
| `cors` | | Let the [gateway answer browsers](#cors) |

## Services

| Key | Default | Meaning |
|---|---|---|
| `name` | required | Unique, a lowercase DNS label of at most 50 characters |
| `namespace` | required | Where the Service is, and where routes are written |
| `service` | `name` | Name of the Kubernetes Service |
| `port` | required | Port of the Service |
| `spec.path` | one of the two | Path of the document on the service |
| `spec.url` | one of the two | Full address of the document |
| `exclude` | | Paths never published, whatever the document says: `/internal/**`, `/users/*/secrets` |
| `extraPaths` | | [Paths outside the document](#extra-paths) |
| `denyPrefixes` | | Answer 404 for what is not published under these prefixes. At most 16. Envoy Gateway only |
| `rules` | | [Authentication and limits](#rules) that the document cannot lift |

All the [settings](#settings) too.

### Extra paths

| Key | Default | Meaning |
|---|---|---|
| `type` | `PathPrefix` | `PathPrefix` or `Exact` |
| `value` | required | The path |
| `timeouts.request` | the service's | At most 10 different ones in a service |
| `auth` | | A provider or `none`. Required where authentication is on |
| `scopes` | | With a `jwt` provider |
| `rateLimit` | the service's | A profile or `none` |

### Rules

| Key | Default | Meaning |
|---|---|---|
| `path` | required | `*` is one segment, `**` at the end is everything after |
| `methods` | all | In capitals: `[GET, DELETE]` |
| `auth` | | A provider, added to what the document asks. Needs `auth.enabled` |
| `scopes` | | With a `jwt` provider |
| `rateLimit` | | A profile, or `none`, instead of the one of the document. The first rule that matches wins |

Each needs `auth` or `rateLimit`. See [how they combine](../auth/rules.md#how-they-combine).

## Providers

Each has a name and exactly one of `jwt`, `apiKey`, `external`, `oidc` and `basic`. Secrets are in the namespace of the service unless you
set `namespace`. In that case Envoy Gateway needs a `ReferenceGrant` there.

### jwt

| Key | Default | Meaning |
|---|---|---|
| `issuer` | required | Equal to the `iss` claim |
| `audiences` | any | One of them in `aud`. At most 8 |
| `jwks.uri` | one of the two | Address of the keys |
| `jwks.configMap` | one of the two | `ConfigMap` with the keys under `jwks` |
| `jwks.cache` | gateway | How long to keep downloaded keys |
| `header`, `cookie`, `query` | `Authorization` | Where the token is, at most one |
| `userClaim` | `sub` | The claim that identifies the caller |
| `claims` | | What every token needs: `name`, `values` (one of them) and `array: true` if the claim is a list |

### apiKey

| Key | Default | Meaning |
|---|---|---|
| `secrets` | required | `[{name, namespace}]`. One entry per client: its name, and its key |
| `header`, `cookie`, `query` | `X-API-Key` | Where the key is, at most one |
| `forward` | `false` | Leave the key in the request the service receives |

### external

| Key | Default | Meaning |
|---|---|---|
| `service` | required | `name`, `namespace`, `port` |
| `protocol` | `http` | `http` or `grpc` |
| `path` | | Goes in front of the path of the request. Only `http` |
| `headers` | | Headers of the request to send, besides `Authorization` |
| `responseHeaders` | | Headers of the answer to pass on to the service. Only `http` |
| `userHeader` | | Header of the answer that identifies the caller |
| `timeout` | gateway | How long to wait for an answer |

### oidc

| Key | Default | Meaning |
|---|---|---|
| `issuer` | required | |
| `clientID` | required | |
| `clientSecret` | required | `name`, `namespace` of a Secret with the key `client-secret` |
| `scopes` | gateway | Scopes to ask for |
| `authorizationEndpoint`, `tokenEndpoint` | from the issuer | Both or neither |
| `callbackPath` | `/oauth2/{service}/callback` | Register it with your provider |
| `logoutPath` | `/oauth2/{service}/logout` | Ends the session |
| `forwardToken` | `false` | Send the access token to the service |

### basic

| Key | Default | Meaning |
|---|---|---|
| `secret` | required | `name`, `namespace` of a Secret with the key `.htpasswd`, with `{SHA}` hashes |

## Rate limits

A profile has `limits`, or the three fields of a single limit directly.

| Key | Default | Meaning |
|---|---|---|
| `requests` | required | How many |
| `per` | required | `second`, `minute`, `hour`, `day`, `month`, `year` |
| `by` | everybody | `user`, `ip`, `header:NAME`, or a list of up to 4 |
| `limits` | | List of `requests`, `per`, `by`. From 1 to 8, all of them apply |
| `scope` | `endpoint` | `endpoint`: each has its counters. `shared`: one set for the service |
| `stable` | from `hour` up | [Counters that last](../limits/index.md#counters-that-last) |

## CORS

| Key | Default | Meaning |
|---|---|---|
| `origins` | required | `https://app.example.com`, `https://*.example.com` or `*` |
| `methods` | gateway | |
| `headers` | | Request headers that browsers may send |
| `exposeHeaders` | | Answer headers that scripts may read |
| `credentials` | `false` | Allow cookies and `Authorization`. Not with `*` |
| `maxAge` | gateway | How long browsers remember the answer |
