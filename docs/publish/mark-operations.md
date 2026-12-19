---
description: Choose which operations of an OpenAPI document are public.
---
# Mark operations

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders:
    get:
      x-autoroute-expose: true      # public
    post: {}                        # private
  /invoices:
    x-autoroute-expose: true        # public, all methods
    get: {}
    delete:
      x-autoroute-expose: false     # except this one
```

The value must be `true` or `false`, not a string. Anything else counts as private, with a warning.

## Opt in or opt out

| `expose` | Public |
|---|---|
| `marked` (default) | Only operations with `x-autoroute-expose: true` |
| `all` | Everything except operations with `x-autoroute-expose: false` |

```yaml
# config.yaml
services:
  - name: catalog
    expose: all
```

::: warning
With `all`, every new operation is public as soon as it is deployed. Use it for services that are public as a whole.
:::

## Keep something private for good

`exclude` wins over any document. The platform team can use it to set limits that application teams cannot lift:

```yaml
# config.yaml
defaults:
  expose: marked
services:
  - name: orders
    exclude:
      - /internal/**          # everything under it
      - /users/*/secrets      # one segment, whatever it is
```

`*` is one whole segment. `**` is allowed only at the end.

## Check before you deploy

`plan` shows the result without a cluster:

```console
$ openapi-autoroute plan --config config.yaml --spec orders=openapi.yaml
orders (namespace shop): 4 matches in 1 routes, 0 not published
  GET      /orders       Exact
  OPTIONS  /orders       Exact
  GET      /orders/{id}  RegularExpression
  OPTIONS  /orders/{id}  RegularExpression
```

Run it in the pipeline of your service to see what a change publishes. See the [command line](../reference/cli.md).

## All the fields

There are three: `x-autoroute-expose`, [`x-autoroute-auth`](../reference/document.md#x-autoroute-auth) and
[`x-autoroute-rate-limit`](../reference/document.md#x-autoroute-rate-limit). Any other field that starts with
`x-autoroute-` is reported as a likely typing mistake.

To set them from your code, see the [framework recipes](frameworks.md).
