---
description: Why a public parameter could reach a private path, and how openapi-autoroute prevents it.
---
# Parameters and private paths

A gateway matches `/orders/{id}` with a regular expression, and `/orders/export` matches it too:

| Operation | Public |
|---|---|
| `GET /orders/{id}` | yes |
| `GET /orders/export` | no |

A simple expression would publish both. openapi-autoroute removes the private word from the parameter, along with
the ways to disguise it: `/orders/Export`, `/orders/%65xport`, `/orders/export.json`, `/orders/export;x=1`.

The same happens between endpoints with different [authentication](../auth/index.md): an open `/orders/{id}` does not match
`/orders/export` when that one wants a token.

## Give parameters a format

This is the best thing you can do in your documents:

```yaml
# openapi.yaml
openapi: 3.0.3
info: {title: Orders, version: 1.0.0}
paths:
  /orders/{id}:
    get:
      x-autoroute-expose: true
      parameters:
        - {name: id, in: path, required: true, schema: {type: string, format: uuid}}
```

Now only a UUID matches. Nothing has to be carved out, and an endpoint that is missing from the document is not
reachable through `{id}` either.

| Schema | Matches |
|---|---|
| `type: string, format: uuid` | a UUID |
| `type: string, format: date` | a date such as `2026-01-31` |
| `type: integer`, `type: number`, `type: boolean` | that type |
| `enum: [open, closed]` | one of the values |
| anything else | one path segment |

When you cannot change the document, say it in the configuration, by parameter name:

```yaml
# config.yaml
defaults:
  paramPatterns:
    "*Id": uuid          # orderId, userId
    year: integer
    slug: any            # I know, and it is fine
```

Values: `uuid`, `integer`, `number`, `date`, `boolean`, `any`.

## Require it

```yaml
# config.yaml
defaults:
  strict: true
```

With `strict`, an operation that has a parameter of unknown format is not published. `any` in `paramPatterns` counts as
an answer. Recommended for new projects.

## When it cannot be done

Sometimes the private path cannot be removed exactly: it has the same shape, it overlaps on several parameters, or the
expression would be longer than the 1024 characters Gateway API allows. Then the public operation is **not
published**, and the log says why:

```console
$ openapi-autoroute plan --config config.yaml --spec orders=openapi.json
  SKIPPED  GET /{kind}/{id}   overlaps the private path GET /orders/export on several parameters
```

Give one of the parameters a format.

::: details Side effects of carving out
In a segment with private siblings, values containing `%` or `;` do not match, and neither does the private word followed by
a dot. Parameters with a format do not have this restriction, because nothing is carved out of them.
:::
