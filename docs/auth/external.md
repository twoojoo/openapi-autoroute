---
description: Let your own HTTP or gRPC service decide who gets through.
---
# External service

When nothing else fits, such as sessions in a database or rules of your own, the gateway can ask your service about each request.

```yaml
# config.yaml
auth:
  checker:
    external:
      service: {name: authz, namespace: auth, port: 80}
      path: /check
      headers: [Cookie]
      userHeader: X-User
      timeout: 500ms
defaults:
  auth: {enabled: true}
```

For `GET /orders/42` the gateway calls `GET /check/orders/42` on `authz`. A 200 lets the request through. Any other answer goes
back to the caller, body and all.

`Authorization` is always sent. List the other headers you need in `headers`.

## A minimal service

```js
import express from 'express'

const sessions = new Map([['s3cret', 'alice']])
const app = express()

app.use('/check', (req, res) => {
  const user = sessions.get(req.get('authorization')?.replace('Bearer ', ''))
  if (!user) return res.status(401).json({ error: 'log in first' })
  res.set('X-User', user).sendStatus(200)
})

app.listen(8080)
```

## Headers

| Field | Meaning |
|---|---|
| `headers` | Headers of the request that your service needs to see |
| `userHeader` | Header of your answer that says who is calling. Passed on to the service, and counted by `by: user` |
| `responseHeaders` | Other headers of your answer to pass on |

::: danger Always send `userHeader`
Set it on **every** 200. If your answer does not have it, the value sent by the caller gets through.
:::

## gRPC

Set `protocol: grpc` and implement the
[Envoy external authorization API](https://www.envoyproxy.io/docs/envoy/latest/api-v3/service/auth/v3/external_auth.proto).
`path` and `responseHeaders` are only for HTTP.

## Good to know

- Your service is now in the path of every request. Run several replicas, and keep it fast.
- If it does not answer, requests are refused.
- If it is in another namespace than the service it protects, Envoy Gateway needs a
  [`ReferenceGrant`](https://gateway-api.sigs.k8s.io/api-types/referencegrant/) there:

```yaml
apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata: {name: gateway-checks, namespace: auth}
spec:
  from: [{group: gateway.envoyproxy.io, kind: SecurityPolicy, namespace: shop}]
  to: [{group: "", kind: Service, name: authz}]
```

[All fields](../reference/configuration.md#external)
