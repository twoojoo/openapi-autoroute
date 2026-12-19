---
description: The commands and flags of openapi-autoroute.
---
# Command line

With Go:

```sh
go install github.com/twoojoo/openapi-autoroute/cmd/openapi-autoroute@latest
```

Or with the container image, choosing a [release](https://github.com/twoojoo/openapi-autoroute/releases):

```sh
docker run --rm -v "$PWD:/work" ghcr.io/twoojoo/openapi-autoroute:0.1.0 \
  plan --config /work/config.yaml --spec orders=/work/openapi.json
```

`--config` takes the [configuration file](configuration.md), not the values of the Helm chart.

## plan

Shows what would be published. It never changes anything.

| Flag | Meaning |
|---|---|
| `--config FILE` | Required |
| `--spec SERVICE=FILE` | Read the document of a service from a file. Repeatable. With all of them, no cluster is needed |
| `--live` | Compare with the cluster: what would be added and removed, and the versions running |
| `-o yaml` | Print the Kubernetes objects |

```console
$ openapi-autoroute plan --config config.yaml --spec orders=openapi.json
orders (namespace shop): 4 matches in 2 routes, 0 not published
  GET      /orders/{id}  RegularExpression  jwt oauth, limit standard 100/minute by user
  OPTIONS  /orders/{id}  RegularExpression  open
  GET      /status       Exact              open, limit standard 100/minute by ip
  OPTIONS  /status       Exact              open
```

The columns are the method, the path, how it is matched, and who may call it and how often. Operations that cannot be published follow, as
`SKIPPED`, with the reason.

## validate

Checks the configuration file. Useful in a pipeline:

```console
$ openapi-autoroute validate --config config.yaml
valid: 2 services
```

## prune

Confirms [removals](../publish/removals.md) that are waiting.

| Flag | Meaning |
|---|---|
| `--service NAME` | Required |
| `--namespace NAME` | Namespace of the controller |
| `--instance NAME` | Instance: the name of the Helm release |
| `--yes` | Apply. Without it the command only lists them |

## run

Keeps the routes in sync. It is what the chart runs.

| Flag | Default | Meaning |
|---|---|---|
| `--config FILE` | `/etc/openapi-autoroute/config.yaml` | Read again at every cycle |
| `--listen ADDRESS` | `:8080` | For `/healthz`, `/readyz` and `/metrics` |
| `--leader-elect` | off | Use a lease, to run more than one replica |

## version

Prints the version.

## Flags for the cluster

| Flag | Default | Meaning |
|---|---|---|
| `--kubeconfig FILE` | in the cluster, then the usual places | |
| `--context NAME` | the current one | |
| `--namespace NAME` | the current one | Where the controller keeps its state |
| `--instance NAME` | `default` | Separates several installations in one cluster |

## In the pipeline of a service

Show reviewers what a change publishes:

```yaml
# .github/workflows/api.yml
name: api
on: pull_request
permissions: {contents: read}
jobs:
  plan:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
      - run: |
          docker run --rm -v "$PWD:/work" ghcr.io/twoojoo/openapi-autoroute:0.1.0 \
            plan --config /work/autoroute.yaml --spec orders=/work/openapi.json | tee -a "$GITHUB_STEP_SUMMARY"
```
