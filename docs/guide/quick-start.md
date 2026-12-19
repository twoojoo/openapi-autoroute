---
description: Publish the endpoints of a service from its OpenAPI document, on a local cluster.
---
# Quick start

You will publish two endpoints of a small service and see that a third one stays private. It takes about ten minutes.

You need a Kubernetes cluster you can experiment on (such as [kind](https://kind.sigs.k8s.io)), `kubectl`, `helm`
and `curl`.

```sh
git clone https://github.com/twoojoo/openapi-autoroute
cd openapi-autoroute
```

## 1. Install a gateway

Skip this if you already have one.

```sh
helm install eg oci://docker.io/envoyproxy/gateway-helm --version v1.7.5 \
  -n envoy-gateway-system --create-namespace --wait
kubectl apply -f examples/quickstart/gateway.yaml
```

This creates the gateway `public`. Its listener accepts routes from other namespaces (`allowedRoutes`), because
routes are written next to each service.

## 2. Start a service

```sh
kubectl apply -f examples/quickstart/orders.yaml
kubectl -n shop rollout status deploy/orders
```

It serves this document on `/openapi.yaml`:

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders/{id}:
    get:
      x-autoroute-expose: true     # public
      security: [{partnerKey: []}]
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
  /orders/export:
    get: {}                        # not marked: private
  /status:
    get:
      x-autoroute-expose: true
      security: []
```

`security` has no effect until you [turn authentication on](protect-an-endpoint.md).

## 3. Install openapi-autoroute

The configuration says which gateway to use and where the document is:

<<< @/../examples/quickstart/values.yaml

`mode: observe` logs the changes and writes nothing. Start with it on a real cluster too.

```sh
helm install openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
  -n openapi-autoroute --create-namespace -f examples/quickstart/values.yaml --wait
kubectl -n openapi-autoroute logs deploy/openapi-autoroute
```

Look for the line `routes would change`:

```json
{"level":"INFO","msg":"routes would change","service":"orders","added":["GET /status","GET ^/orders/…$","OPTIONS /status","OPTIONS ^/orders/…$"],"removed":[]}
```

`OPTIONS` is there for browsers, which send it before some requests.

## 4. Write the routes

```sh
helm upgrade openapi-autoroute oci://ghcr.io/twoojoo/charts/openapi-autoroute \
  -n openapi-autoroute -f examples/quickstart/values.yaml --set config.mode=enforce --wait
kubectl -n openapi-autoroute rollout restart deploy/openapi-autoroute
kubectl -n openapi-autoroute rollout status deploy/openapi-autoroute
kubectl -n shop get httproutes
```

The restart only saves time. A running controller reads a new configuration by itself, but Kubernetes can take more than a minute to
hand it over.

## 5. Try it

Open a connection to the gateway, in another terminal:

```sh
kubectl -n envoy-gateway-system port-forward \
  "$(kubectl -n envoy-gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=public -o name)" 8888:80
```

```console
$ curl -H 'Host: api.example.com' localhost:8888/orders/42
orders answered /orders/42
$ curl -H 'Host: api.example.com' localhost:8888/status
orders answered /status
$ curl -o /dev/null -sw '%{http_code}\n' -H 'Host: api.example.com' localhost:8888/orders/export
404
```

`/orders/export` looks like an `/orders/{id}`, but it is in the document and not marked. It was
[carved out](../publish/parameters.md) of the route.

## Next

- [Protect an endpoint](protect-an-endpoint.md): ask for an API key, on this same cluster.
- [Framework recipes](../publish/frameworks.md): mark operations from your code.
- [Connect services](../publish/connect-services.md): the configuration for real services.
