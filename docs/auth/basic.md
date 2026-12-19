---
description: Protect internal tools with a user name and a password.
---
# Basic

```yaml
# config.yaml
auth:
  staff:
    basic:
      secret: {name: staff}      # key ".htpasswd"
defaults:
  auth: {enabled: true}
```

```sh
htpasswd -cbs .htpasswd carol "$PASSWORD"      # -s: SHA, the only format Envoy reads
kubectl -n shop create secret generic staff --from-file=.htpasswd
```

```yaml
security: [{staff: []}]
```

Your service receives the name in `X-Autoroute-Login`. A wrong or missing password gets a 401.

::: warning
`{SHA}` hashes are weak: whoever reads the Secret can guess short passwords. Use long random ones, only over HTTPS, and prefer
[JWT](jwt.md) or [OIDC](oidc.md) for people.
:::

It cannot be combined with a provider that reads the `Authorization` header, such as `jwt` by default.

[All fields](../reference/configuration.md#basic)
