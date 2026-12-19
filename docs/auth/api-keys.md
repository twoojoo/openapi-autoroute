---
description: Identify partners and scripts with API keys kept in Kubernetes Secrets.
---
# API keys

```yaml
# config.yaml
auth:
  partners:
    apiKey:
      secrets: [{name: partners}]
      header: X-API-Key          # the default; or cookie, or query
defaults:
  auth: {enabled: true}
```

```yaml
security: [{partners: []}]
```

## Create keys

One Secret entry per client: its name, and its key.

```sh
kubectl -n shop create secret generic partners \
  --from-literal=acme="$(openssl rand -hex 32)" \
  --from-literal=globex="$(openssl rand -hex 32)"
```

The Secret lives in the namespace of the service. A missing one keeps the endpoints closed. openapi-autoroute only names Secrets
and has no permission to read them: your gateway does.

To replace a key without downtime, add a second Secret to `secrets` with the new keys, move the clients, then remove the old one.

::: warning Envoy Gateway 1.7.0
It accepts only the first key of a Secret. Use 1.7.1 or later.
:::

## What your service receives

`X-Autoroute-Client` holds the name of the client, such as `acme`. The key is removed from the request, unless you set
`forward: true`. The name is also what `by: user` counts in [rate limits](../limits/index.md).

## Good to know

- A request with a wrong or missing key gets a 401.
- API keys have no scopes. An operation that asks for some is not published. Use [JWT](jwt.md), or one provider per
  group of clients.
- Keys in `query` end up in logs.

[All fields](../reference/configuration.md#apikey)
