---
description: The fields that openapi-autoroute reads from an OpenAPI document.
---
# Document fields

OpenAPI 3.x and Swagger 2.0, in JSON or YAML, up to 20 MiB.

## `x-autoroute-expose`

| On | Value |
|---|---|
| An operation, or a path for all its methods | `true` or `false` |

The one on the operation wins. See [mark operations](../publish/mark-operations.md).

## `x-autoroute-auth`

| On | Value |
|---|---|
| An operation, a path, or the whole document | `none`, the name of a provider, or an object |

```yaml
x-autoroute-auth: none
x-autoroute-auth: oauth
x-autoroute-auth: {use: oauth, scopes: [orders.read]}
x-autoroute-auth: {use: [oauth, partners]}
```

It **wins over `security`**, wherever each of the two is, and uses the names of [providers](configuration.md#providers), not of security schemes. A list in `use`
means all of them. `scopes` is allowed with one provider only.

If authentication is off for the service, an operation that asks for a provider here is not published.

## `x-autoroute-rate-limit`

| On | Value |
|---|---|
| An operation, a path, or the whole document | The name of a [profile](../limits/index.md), or `none` |

Without it the `rateLimit` of the service applies.

## Standard fields

| Field | Used for |
|---|---|
| `paths` | Methods and paths. Published as they are |
| `basePath` (Swagger 2.0) | Added in front of every path |
| `security`, on the document and on operations | [Authentication](../auth/index.md), where it is on |
| `parameters` in `path` | `type`, `format` and `enum` decide [what a parameter matches](../publish/parameters.md) |
| `$ref` | Followed inside the document. References to other files are refused |

Ignored: `servers` (with a warning if it has a path) and `securitySchemes`, since the configuration says how a scheme is checked.

## Not published

These are skipped, and reported:

- greedy parameters such as `{path*}`;
- operations behind a `$ref` to another file;
- [what cannot be told apart from a private path](../publish/parameters.md#when-it-cannot-be-done);
- [what the gateway cannot check](../auth/index.md#closed-unless-you-say-otherwise), where authentication is on.

`HEAD` is published only if it is documented.
