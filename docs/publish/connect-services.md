---
description: Tell openapi-autoroute where your services, documents and gateways are.
---
# Connect services

```yaml
# config.yaml
defaults:                              # for every service
  parentRefs: [{name: public, namespace: gateways, sectionName: https}]
  hostnames: [api.example.com]
services:
  - name: orders
    namespace: shop
    port: 80
    spec: {path: /openapi.json}

  - name: catalog
    namespace: shop
    service: catalog-api               # when the Service has another name
    port: 8080
    spec: {path: /v3/api-docs}
    hostnames: [catalog.example.com]   # overrides the default
```

Everything under `defaults` can be overridden by a service. The file is read again at every cycle, so a change needs no
restart. Unknown fields are errors: a typing mistake never silently changes what is public.

In the Helm chart, this whole file goes under [`config`](../reference/helm.md).

## Where the document is

| Setting | Use it when |
|---|---|
| `spec.path: /openapi.json` | The service serves its own document. Needed for [rolling updates by version](../operate/rollouts.md) |
| `spec.url: https://…` | The document is somewhere else. Every endpoint then goes to all pods of the service |

OpenAPI 3.x and Swagger 2.0 both work, in JSON or YAML. The `basePath` of Swagger 2.0 is added to the paths. `servers`
in OpenAPI 3.x is ignored, with a warning if it has a path.

The document is downloaded **without credentials**, from inside the cluster. It is not published unless you mark it.

## Which gateway

`parentRefs` names one or more `Gateway`s. `sectionName` picks a listener. The listener must accept routes from the
namespace of the service:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: public, namespace: gateways}
spec:
  gatewayClassName: eg
  listeners:
    - name: https
      port: 443
      protocol: HTTPS
      tls: {certificateRefs: [{name: api-example-com}]}
      allowedRoutes: {namespaces: {from: All}}
```

`hostnames` is required. A route without one would answer on every host of the gateway.

## Timeouts

```yaml
# config.yaml
defaults:
  timeouts: {request: 60s}      # the whole time a request may take
services:
  - name: reports
    timeouts: {request: 0s}     # no limit
```

When not set, the gateway decides. Envoy Gateway 1.7 gives up after 15 seconds, with a 504.

## Two services, same path

If two services claim the same method, path and host, the first in the file gets it. The other is reported.
