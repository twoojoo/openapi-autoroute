# openapi-autoroute

**Your services describe their API. Your gateway follows.**

**[Documentation](https://twoojoo.github.io/openapi-autoroute/)** ·
[Quick start](https://twoojoo.github.io/openapi-autoroute/guide/quick-start) ·
[Examples](examples)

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

## What you get

- **[Endpoint by endpoint](docs/publish/mark-operations.md).** Method and path, with private paths
  [carved out](docs/publish/parameters.md) of public parameters. What cannot be published safely stays closed, and the log says why.
- **[Safe rolling updates](docs/operate/rollouts.md).** While old and new pods run side by side, a new endpoint goes only to new pods
  and a removed one only to old pods. Rollbacks and failed releases work the same way.
- **[Authentication](docs/auth/index.md)**, on Envoy Gateway. The standard `security` of your document becomes a check on the gateway: JWT,
  API keys, your own service, OIDC, basic.
- **[Rate limits](docs/limits/index.md)**, on Envoy Gateway. Named profiles, per user, address, header or in total.
- **[Rules](docs/auth/rules.md)** of the platform team that no document can lift.

## Quick start

1. Mark what is public, in the document your service serves:

   ```yaml
   paths:
     /orders/{id}:
       get:
         x-autoroute-expose: true
   ```

   From [NestJS, FastAPI, Fastify, Express or Spring Boot](docs/publish/frameworks.md) it is one line of code.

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

3. Install it, read the log, then switch to `mode: enforce`:

   ```sh
   helm install openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
     -n openapi-autoroute --create-namespace -f values.yaml
   ```

The gateway listener must accept routes from the namespaces of your services (`allowedRoutes`). To try everything on a local
cluster, follow the [guided quick start](docs/guide/quick-start.md).

## Learn more

- [How it works](docs/guide/how-it-works.md), and what happens when something fails
- [Every field of the configuration](docs/reference/configuration.md)
- [Security model](docs/reference/security.md): what this does and does not protect from
- [Compatibility and limits](docs/reference/limits.md)
- [Performance](docs/operate/performance.md)

## Development

```sh
make test   # vet, unit and property tests
make fuzz   # a minute of fuzzing
make e2e    # throwaway k3s in Docker with Envoy Gateway
make scale  # large documents: correctness, latency, memory
make policies # authentication and rate limits on a real gateway
make rollout # releases, failures and rollbacks under traffic
make docs # the documentation, on http://localhost:5173/openapi-autoroute/
ROUNDS=1600 go test -run RandomReleases ./internal/engine   # more random releases than usual
```

## License

[Apache-2.0](LICENSE)
