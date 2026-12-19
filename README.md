# openapi-autoroute

**Your services describe their API. Your gateway follows.**

openapi-autoroute reads the OpenAPI documents of your services and keeps
[Gateway API](https://gateway-api.sigs.k8s.io) `HTTPRoute`s in sync with them. Mark an operation
with `x-autoroute-expose: true`, deploy, and it is public. Remove it, and the route goes away.

It is **not a proxy**. Traffic stays on the gateway you already run (Envoy Gateway or any other
Gateway API implementation that supports regular expressions). If openapi-autoroute stops, every
route keeps working.

```
 orders   /openapi.json ─┐
 catalog  /openapi.json ─┼─▶ openapi-autoroute ─▶ HTTPRoutes ─▶ your gateway ◀─ clients
 users    /openapi.yaml ─┘        (every 30s)
```

> Early version (0.x): the configuration may still change. Start with `mode: observe`.

## Why not one prefix per service?

A `/orders` prefix route exposes everything under it, including the endpoint somebody adds next
month for internal use. Here the public surface is the list of marked operations, by method and
path. Everything else is a 404 at the gateway.

## Rolling updates

While old and new pods run side by side, a new endpoint goes only to new pods and a removed one only to
old pods, until the last of them is gone. Endpoints that do not change notice nothing. Rollbacks and
failed releases work the same way. See [docs/rollouts.md](docs/rollouts.md).

## Authentication and rate limits

On Envoy Gateway it can also enforce the standard `security` of your document (JWT, API keys, external
authorization, OIDC, basic) and a rate limit per endpoint. An endpoint is never published before its
policy is in force. See [docs/policies.md](docs/policies.md).

## Quick start

1. Mark what is public, in the document your service serves:

   ```yaml
   paths:
     /orders/{id}:
       get:
         x-autoroute-expose: true
   ```

   With NestJS: `@ApiExtension('x-autoroute-expose', true)`. With FastAPI:
   `@app.get("/orders/{id}", openapi_extra={"x-autoroute-expose": True})`.

   It also works on a whole path, for all its methods. The others are `x-autoroute-auth` and
   `x-autoroute-rate-limit`: any other `x-autoroute-*` is reported as a likely typing mistake.

2. Write the configuration:

   ```yaml
   # values.yaml
   config:
     mode: observe            # only logs what it would do
     defaults:
       parentRefs: [{name: public, namespace: gateways, sectionName: https}]
       hostnames: [api.example.com]
     services:
       - name: orders
         namespace: shop
         port: 80
         spec: {path: /openapi.json}
   ```

3. Preview it on your machine. No cluster needed, only Go
   (`go install github.com/twoojoo/openapi-autoroute/cmd/openapi-autoroute@latest`) or the container image:

   ```console
   $ openapi-autoroute plan --config config.yaml --spec orders=openapi.json
   orders (namespace shop): 4 matches in 1 routes, 0 not published
     GET      /orders       Exact
     OPTIONS  /orders       Exact
     GET      /orders/{id}  RegularExpression
     OPTIONS  /orders/{id}  RegularExpression
   ```

4. Install it, read the logs, then switch to `mode: enforce`:

   ```sh
   helm install openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
     -n openapi-autoroute --create-namespace -f values.yaml
   ```

The gateway listener must accept routes from the namespaces of your services (`allowedRoutes`).

## Configuration

Everything under `defaults` can be overridden by a service. The file is read again at every cycle;
if it is broken the previous version stays in use. Unknown fields are errors.

| Key | Default | Meaning |
|---|---|---|
| `interval` | `30s` | Time between cycles |
| `timeout` | `10s` | Limit for downloading a document |
| `mode` | `enforce` | `observe` logs the changes and writes nothing |
| `conflictCheck` | `true` | Warn when someone else's route already sends a whole prefix to the same service. Needs to list all `HTTPRoute`s |
| `auth`, `rateLimits` | | Named [providers and limits](docs/policies.md#in-the-configuration). Envoy Gateway only |

Under `defaults` or in a service:

| Key | Default | Meaning |
|---|---|---|
| `parentRefs` | required | Gateways: `name`, `namespace`, `sectionName` |
| `hostnames` | required | Public host names |
| `expose` | `marked` | `marked`: only `x-autoroute-expose: true`. `all`: everything except `x-autoroute-expose: false` |
| `removal.policy` | `drain` | When an operation leaves the document. `drain`: routed to the old pods until they are gone. `immediate`: closed at the first ready new pod. `delayed`: kept for `removal.after`. `manual`: kept until you confirm |
| `removal.after` | `5m` | Grace period for `delayed`, and for `drain` when versions are not visible |
| `rollout.byVersion` | `true` | Read the document of each running version and route by version. Needs read access to pods, ReplicaSets and EndpointSlices, and write access to Services |
| `rollout.readinessGate` | `false` | Open the [readiness gate](docs/rollouts.md#the-readiness-gate) of pods that have one |
| `maxRemovalPercent` | `50` | If more than this share would go at once, nothing goes until you confirm. Up to 5 removals are always allowed |
| `settle` | `5m` | How long the document must keep showing a more permissive version of an operation it already had (private to public, or a parameter that lost its format) before it is believed. At least 3 reads in a row. Only used when versions are not visible |
| `strict` | `false` | Do not publish operations with a parameter of unknown format. Recommended: such a parameter may also match paths missing from the document. `any` in `paramPatterns` is an answer too |
| `timeouts.request` | gateway | Whole time a request may take, such as `120s`; `0s` is no limit. When not set the gateway decides: 15 seconds on Envoy Gateway 1.7, then a 504 |
| `preflight` | `true` | Also route `OPTIONS` on public paths, for CORS |
| `paramPatterns` | | What path parameters contain, by name: `{"*Id": uuid}`. Values: `uuid`, `integer`, `number`, `date`, `boolean`, `any` |
| `auth` | off | `enabled`, and `schemes` to map the names of the document to providers |
| `rateLimit` | | Profile for operations that do not choose one |
| `cors` | | Let the gateway answer preflights instead of the service |

Only in a service:

| Key | Meaning |
|---|---|
| `name`, `namespace`, `port` | Required. `service` sets the Kubernetes Service when it differs from `name` |
| `spec.path` or `spec.url` | Where the document is: a path on the service, or a full address |
| `exclude` | Paths never published, whatever the document says: `/internal/**`, `/users/*/secrets` |
| `denyPrefixes` | Answer 404 for everything under these prefixes that is not published, such as `[/api]`. Needed when another route catches the rest of the host, typically a frontend on `/`. Envoy Gateway only |
| `extraPaths` | Paths that are not in the document, such as WebSockets: `{type: PathPrefix, value: /socket.io}`. Each can have its own `timeouts` and `rateLimit`. With `auth.enabled`, `auth` is required: a provider or `none` |
| `rules` | Authentication and limits by path that the document [cannot lift](docs/policies.md#rules) |

A full example is in [examples/config.yaml](examples/config.yaml).

## What happens when

| Event | Effect |
|---|---|
| New public operation | Routed to the pods that have it, as soon as one is ready |
| Operation gone from the document | Removed according to `removal` |
| Private operation becomes public | Routed to the new pods. When versions are not visible, after `settle` |
| Operation still there but no longer public | Closed at the first ready pod that says so |
| Operation excluded in the configuration | Removed at the next cycle |
| Document unreachable, broken or empty | Routes stay as they are |
| Service removed from the configuration | Its routes follow `defaults.removal` |
| Two services claim the same method, path and host | The first in the file wins, the other is reported |
| Controller stopped or uninstalled | Routes stay |

To confirm removals held back by `manual` or `maxRemovalPercent`:

```sh
openapi-autoroute prune --namespace openapi-autoroute --instance openapi-autoroute --service orders
```

It lists them; add `--yes` to apply.

## Private paths behind a parameter

If `/orders/{id}` is public and `/orders/export` is not, the obvious regex would publish both.
openapi-autoroute carves the private word out of the parameter, including `Export`, `%65xport` and
`export.json`. When it cannot do that exactly, it does **not** publish the operation and says why.
Giving the parameter a format (`format: uuid`) solves most cases.

Read [docs/security.md](docs/security.md) for what this does and does not protect from.

## Replacing a prefix route

1. Install in `observe`, compare the log with the paths in use, then `enforce`. The old prefix route
   still serves whatever is missing, so nothing changes for clients.
2. Remove the prefix route.
3. Only then add `denyPrefixes`, if something else answers on the same host. With both in place the
   older of two equal prefixes wins, which the controller reports.

## Limits

- It does not authenticate by itself: without [policies](docs/policies.md), your services still must.
- Paths are published as they are in the document: no rewriting, and `servers` is ignored.
- `HEAD` is routed only if documented.
- Greedy parameters (`{path*}`) and external `$ref`s are skipped, and reported.
- A new version of a service is noticed at once; a document that changes without a release, within one
  `interval`.

## Performance

Measured by `make scale` on a laptop, with one Envoy and generated documents, against a single
prefix route to the same service:

| Operations | Routes | Change live after | Median latency | Envoy memory |
|---|---|---|---|---|
| 250 | 3 | 2 s | 1.3 → 1.5 ms | 34 MiB |
| 1000 | 8 | 3 s | 1.3 → 1.8 ms | 60 MiB |
| 3000 | 21 | 16 s | 1.3 → 3.3 ms | 129 MiB |

With a token and a rate limit on every operation (`POLICIES=1`), Redis on the same laptop:

| Operations | Counters | Routes | Change live after | Median latency | Envoy memory |
|---|---|---|---|---|---|
| 300 | per minute | 3 | 2 s | 0.8 → 3.6 ms | 36 MiB |
| 1000 | per minute | 9 | 7 s | 0.9 → 3.9 ms | 85 MiB |
| 300 | per day | 128 | 8 s | 1.2 → 3.2 ms | 95 MiB |
| 1000 | per day | 425 | 28 s | 1.7 → 4.8 ms | 196 MiB |

With `interval: 2s`; add yours. Open WebSockets survive route changes, and a request timeout does not
cut them.

## Metrics

On `:8080/metrics`, by service: `autoroute_endpoints`, `autoroute_skipped_operations`,
`autoroute_pending_removals`, `autoroute_settling_changes`, `autoroute_removals_held`, `autoroute_spec_up`,
`autoroute_spec_last_success_timestamp_seconds`, `autoroute_rejected_routes`,
`autoroute_policies`, `autoroute_rejected_policies`, `autoroute_rolling_out`, `autoroute_pinned_endpoints`, `autoroute_gated_pods`, `autoroute_errors_total`, `autoroute_changes_total`. Global: `autoroute_config_up`,
`autoroute_last_cycle_timestamp_seconds`, `autoroute_cycle_duration_seconds`.

## Development

```sh
make test   # vet, unit and property tests
make fuzz   # a minute of fuzzing
make e2e    # throwaway k3s in Docker with Envoy Gateway
make scale  # large documents: correctness, latency, memory
make policies # authentication and rate limits on a real gateway
make rollout # releases, failures and rollbacks under traffic
ROUNDS=1600 go test -run RandomReleases ./internal/engine   # more random releases than usual
```

## License

[Apache-2.0](LICENSE)
