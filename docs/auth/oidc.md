---
description: Send people to a login page before they reach an endpoint.
---
# OIDC login

For pages that people open in a browser, such as an admin panel or API documentation. Without a session the gateway sends them to
the login page of your identity provider and back.

```yaml
# config.yaml
auth:
  login:
    oidc:
      issuer: https://id.example.com
      clientID: shop
      clientSecret: {name: oidc-shop}      # key "client-secret"
      scopes: [openid, email]
defaults:
  auth: {enabled: true}
```

```sh
kubectl -n shop create secret generic oidc-shop --from-literal=client-secret="$CLIENT_SECRET"
```

```yaml
security: [{login: []}]
```

## Register the callback

Tell your provider that this address is allowed, for each service that uses the login:

```
https://api.example.com/oauth2/orders/callback
```

It is `callbackPath`, by default `/oauth2/{service}/callback`. Opening `logoutPath`, by default `/oauth2/{service}/logout`, ends the
session. Both are published by themselves and answered by the gateway.

`{service}` is replaced with the name of the service. Keep it when you change these paths: two services of one host cannot share them.

## Good to know

- It is for browsers. An API client gets a redirect, not a 401. Use [JWT](jwt.md) for those.
- It cannot be combined with other providers on the same operation.
- It does not tell the service who is calling, so `by: user` does not work. Set `forwardToken: true` to send the access token to
  the service.
- If your provider has no discovery document, set both `authorizationEndpoint` and `tokenEndpoint`. Envoy Gateway 1.10 reads
  discovery documents only over `https`.

[All fields](../reference/configuration.md#oidc)
