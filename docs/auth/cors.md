---
description: Choose whether your service or the gateway answers browsers.
---
# CORS

## Your service answers (default)

`OPTIONS` on public paths goes to your service, without authentication, because browsers never send credentials with it. Nothing to
configure.

There is one catch with [authentication](index.md) or [rate limits](../limits/index.md): a 401 or 429 comes from the gateway, without CORS
headers. A browser hides such an answer from your code, which only sees a network error.

## The gateway answers

```yaml
# config.yaml
defaults:
  cors:
    origins: [https://app.example.com, "https://*.preview.example.com"]
    methods: [GET, POST, DELETE]
    headers: [Authorization, Content-Type]
    exposeHeaders: [X-Request-Id]
    credentials: true
    maxAge: 1h
```

The gateway answers `OPTIONS` requests and adds the headers to every answer, its own errors included. Remove CORS from your service, or
browsers may see the headers twice.

`credentials: true` is refused together with an origin that means everybody (`*`).

## No `OPTIONS` at all

For an API that no browser calls:

```yaml
# config.yaml
defaults:
  preflight: false
```
