---
description: From a symptom to its cause, with the command that shows it.
---
# Troubleshooting

Start here. It shows what the controller wants, without changing the cluster:

```sh
openapi-autoroute plan --config config.yaml --live
```

And what it said:

```sh
kubectl -n openapi-autoroute logs deploy/openapi-autoroute | grep -v '"level":"INFO"'
```

## An endpoint answers 404

1. **Is it marked?** `plan` lists every public operation. A value like `"true"`, in quotes, counts as private.
2. **Was it skipped?** Look for `SKIPPED` in `plan`, or `public operations not published` in the log:

   | Reason | What to do |
   |---|---|
   | `the document does not say who may call it` | Add `security`, or `security: []` if it is for everybody |
   | `no auth provider is called "…"` | Add the provider, or map the scheme in [`auth.schemes`](../auth/index.md) |
   | `only jwt providers can be alternatives to each other` | Choose one with `x-autoroute-auth` |
   | `provider "…" cannot check scopes, only jwt can` | Remove the scopes, or use [JWT](../auth/jwt.md) |
   | `rate limit "…" counts by user, and nothing here identifies one` | Ask for authentication, or choose a profile without `by: user` |
   | `overlaps the private path …`, `has the same shape as …` | Give the parameter [a format](../publish/parameters.md) |
   | `too many private paths under the same parameter` | The same |

3. **Did the gateway accept it?** Look for `the gateway refused a route or a policy`. Often the listener does not accept routes from
   that namespace, or a Secret is missing.
4. **Is the host right?** `curl -H 'Host: api.example.com'` must match `hostnames`.
5. **Is it still rolling out?** A new endpoint opens when the first pod that has it is ready.

## A change of the configuration has no effect

Kubernetes can take more than a minute to hand it to the controller. Wait, or [restart it](install.md#upgrade). If the log says
`configuration is invalid`, the previous one is still in use.

## An endpoint answers 401 or 403 to a valid token

| Answer | Check |
|---|---|
| 401 | `issuer` must be equal to the `iss` claim, to the last slash. `audiences` must contain `aud` |
| 401 | The gateway must be able to download `jwks.uri` from inside the cluster |
| 403 | The token needs **all** the scopes of the operation and of the [rules](../auth/rules.md), and the `claims` of the provider |

The access log of Envoy has the exact reason in `response_code_details`.

## An endpoint with a limit answers 500

Rate limits were switched off in Envoy Gateway, or Redis does not answer and `failClosed` is on. See [Redis](../limits/redis.md).

## Limits do not limit

- The gateway may have refused them: look for `the gateway refused a route or a policy`. Rate limits must be
  [switched on](../limits/redis.md#set-it-up) in Envoy Gateway, which then needs a restart.
- The rate limit service takes longer than its timeout, 20 ms by default, and requests pass uncounted. Raise it and consider
  [`failClosed`](../limits/redis.md#when-redis-does-not-answer).
- With `by: ip`, all clients may share the address of your load balancer, or the other way round. Set `clientIPDetection`.

## New pods never become ready

With the [readiness gate](rollouts.md#the-readiness-gate), pods wait for their routes. The reason is in their events:

```sh
kubectl -n shop describe pod -l app=orders
```

Usually the document cannot be read, the gateway refused a route, or the controller is not running.

## A removed endpoint still answers

- `removal.policy` may be `delayed` or `manual`. See [remove endpoints](../publish/removals.md).
- `removals suspended` in the log means that too many disappeared at once. Check the document, then run `prune`.
- Another route may send the whole prefix to the service. The controller warns about those it finds.

## "versions are not visible"

The controller cannot tell old pods from new ones, and treats the service as a whole. The log has the cause. See
[when versions are not visible](rollouts.md#when-versions-are-not-visible).

## "document not usable"

Try the download from the cluster:

```sh
kubectl -n shop run try --rm -it --restart=Never --image=curlimages/curl -- \
  -sS -o /dev/null -w '%{http_code}\n' http://orders.shop.svc/openapi.json
```

A redirect to another host is refused, and so are documents over 20 MiB.

## Still stuck?

[Open an issue](https://github.com/twoojoo/openapi-autoroute/issues) with the output of `plan`. Please replace real API documents with
a small made-up example.
