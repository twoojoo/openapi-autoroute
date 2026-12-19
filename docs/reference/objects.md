---
description: The Kubernetes objects that openapi-autoroute creates, with examples.
---
# Kubernetes objects

Everything it writes has these labels, and it never changes objects without them:

```yaml
app.kubernetes.io/managed-by: openapi-autoroute
autoroute.twoojoo.github.io/instance: openapi-autoroute     # the installation
autoroute.twoojoo.github.io/service: orders
```

| Object | Name | When |
|---|---|---|
| `HTTPRoute` | `autoroute-orders-…` | Always. One or more per service |
| `SecurityPolicy` | `autoroute-orders-a…` | [Authentication](../auth/index.md) or [CORS](../auth/cors.md). One for each different set of rules |
| `BackendTrafficPolicy` | `autoroute-orders-l…` | [Rate limits](../limits/index.md). One per profile |
| `Service` | for one version | During a [rolling update](../operate/rollouts.md), for endpoints that not every version has. Deleted a minute after the last use |
| `HTTPRouteFilter` | with the `denyPrefixes` route | `denyPrefixes` |
| `ConfigMap`, `Lease` | in its own namespace | State, and the choice of the replica at work |

```sh
kubectl get httproute,securitypolicy,backendtrafficpolicy -A -l app.kubernetes.io/managed-by=openapi-autoroute
```

Names may change between versions. Select by label.

## An example

For `GET /orders/{id}`, with a `uuid` parameter, `security: [{bearerAuth: [orders.read]}]` and a limit of 100 requests a minute per user,
`plan -o yaml` prints the objects below, here without labels and annotations.

The route:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: autoroute-orders-pc37f0b2680-0, namespace: shop}
spec:
  hostnames: [api.example.com]
  parentRefs: [{group: gateway.networking.k8s.io, kind: Gateway, name: public, namespace: gateways, sectionName: https}]
  rules:
    - matches:
        - method: GET
          path:
            type: RegularExpression
            value: ^/orders/[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$
      filters:
        - type: RequestHeaderModifier      # nobody can pretend to be someone else
          requestHeaderModifier: {remove: [X-Autoroute-Client, X-Autoroute-Login]}
      backendRefs: [{group: "", kind: Service, name: orders, port: 80, weight: 1}]
      timeouts: {request: 60s}
```

Who may call it:

```yaml
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata: {name: autoroute-orders-a14e36f142c, namespace: shop}
spec:
  targetSelectors:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      matchLabels: {autoroute.twoojoo.github.io/auth: 14e36f142c}
  jwt:
    providers:
      - name: oauth
        issuer: https://id.example.com
        audiences: [shop]
        remoteJWKS: {uri: https://id.example.com/jwks, cacheDuration: 3600s}
        claimToHeaders: [{claim: sub, header: X-Autoroute-User}]
  authorization:
    defaultAction: Deny
    rules:
      - name: oauth
        action: Allow
        principal: {jwt: {provider: oauth, scopes: [orders.read]}}
```

How often:

```yaml
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: BackendTrafficPolicy
metadata: {name: autoroute-orders-l2992a98ec4, namespace: shop}
spec:
  mergeType: StrategicMerge                # keeps timeouts and retries set on the Gateway
  targetSelectors:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      matchLabels: {autoroute.twoojoo.github.io/limit: 2992a98ec4}
  rateLimit:
    type: Global
    global:
      rules:
        - clientSelectors: [{headers: [{name: X-Autoroute-User, type: Distinct}]}]
          limit: {requests: 100, unit: Minute}
        - clientSelectors: [{headers: [{name: X-Autoroute-User, type: RegularExpression, value: .+, invert: true}]}]
          limit: {requests: 100, unit: Minute}
```

## Your own policies

- A policy you attach to the whole `Gateway` works for these routes too, with one exception: a `SecurityPolicy` there does **not** apply to
  routes that have their own. The controller warns when it finds one.
- Do not attach policies to these routes or to temporary Services by name. Select routes by label.
