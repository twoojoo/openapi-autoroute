---
description: Latency, memory and update times measured with up to 3000 operations.
---
# Performance

Measured with `make scale` on a laptop (Core i7-8650U), with one Envoy and generated documents. Your numbers will differ: look at the
differences, not at the absolute values.

Latency compares a single prefix route to the same service (before the arrow) with the routes of openapi-autoroute (after it).

## Routes only

| Operations | Routes | Change live after | Median latency | Envoy memory |
|---|---|---|---|---|
| 250 | 3 | 2 s | 1.3 → 1.5 ms | 34 MiB |
| 1000 | 8 | 3 s | 1.3 → 1.8 ms | 60 MiB |
| 3000 | 21 | 16 s | 1.3 → 3.3 ms | 129 MiB |

## With a token and a rate limit on every operation

Redis ran on the same laptop.

| Operations | Counters | Routes | Change live after | Median latency | Envoy memory |
|---|---|---|---|---|---|
| 300 | per minute | 3 | 2 s | 0.8 → 3.6 ms | 36 MiB |
| 1000 | per minute | 9 | 7 s | 0.9 → 3.9 ms | 85 MiB |
| 300 | per day | 128 | 8 s | 1.2 → 3.2 ms | 95 MiB |
| 1000 | per day | 425 | 28 s | 1.7 → 4.8 ms | 196 MiB |

About 42% of the generated operations are public. The controller itself used 22 MiB at most.

All with `interval: 2s`. A document that changes without a release is noticed within one `interval`, so add yours.

## What costs

- **Private paths next to parameters** make expressions longer. [Formats](../publish/parameters.md#give-parameters-a-format) keep them short.
- **Counters that last** need one route per endpoint. Use `scope: shared` or `stable: false` where you do not need them.
- **A trip to Redis** on every request with a limit.

## Measure your own document

```sh
SPEC=openapi.json make scale
```
