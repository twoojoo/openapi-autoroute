---
description: What happens to a route when its operation leaves the document.
---
# Remove endpoints

Delete the operation from the document, or its mark, and deploy. What happens next depends on which of the two you did.

| Change | Effect |
|---|---|
| Still in the document, no longer public | Closed at the first ready pod that says so |
| Gone from the document | Follows `removal.policy` |

## Policies

| `removal.policy` | The endpoint |
|---|---|
| `drain` (default) | Goes to old pods until they are gone, then closes |
| `immediate` | Closes at the first ready new pod |
| `delayed` | Stays for `removal.after` (5 minutes by default) |
| `manual` | Stays until you confirm |

```yaml
# config.yaml
defaults:
  removal: {policy: drain}
services:
  - name: payments
    removal: {policy: manual}
  - name: orders
    removal: {policy: delayed, after: 1h}
```

When [versions are not visible](../operate/rollouts.md#when-versions-are-not-visible), `drain` works like `delayed`.

## The safety net

A broken build can serve a document with half of its endpoints missing. If more than `maxRemovalPercent` (50 by
default) would go at once, nothing goes. The log says `removals suspended`, and `autoroute_removals_held` becomes 1. Up
to 5 removals are always allowed.

If the document cannot be downloaded, is broken or is empty, all routes stay as they are.

## Confirm

`prune` lists what is waiting. Add `--yes` to apply:

```sh
openapi-autoroute prune --namespace openapi-autoroute --instance openapi-autoroute --service orders
openapi-autoroute prune --namespace openapi-autoroute --instance openapi-autoroute --service orders --yes
```
