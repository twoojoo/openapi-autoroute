---
description: How endpoints follow old and new pods during a rolling update, a rollback or a failed release.
---
# Rolling updates

During a rolling update old and new pods run side by side, with different documents. Behind one
Service, a new endpoint may land on an old pod and an old endpoint on a new one: both answer 404.

openapi-autoroute reads the document of **each version** and sends every endpoint only to pods that
have it. Endpoints that do not change keep using your Service and all its pods.

<RolloutDiagram />

There is nothing to configure. It works like this for every Deployment whose document is read with `spec.path`.

A version is the set of pods a Deployment creates from one template (`pod-template-hash`). It is
*active* when at least one of its pods is ready. The *target* is the one with the highest revision,
so a rollback is a rollout like any other.

## What happens to each endpoint

| Endpoint | New pods started, none ready | Old and new pods ready | Only new pods |
|---|---|---|---|
| Unchanged | all pods | all pods | all pods |
| New | closed | new pods | all pods |
| Removed, `removal.policy: drain` | old pods | old pods | closed |
| Removed, `immediate` | old pods | closed | closed |
| Removed, `delayed` or `manual` | old pods | old pods | all pods until it expires or you confirm |
| Public, now private | old pods | closed | closed |
| Private, now public | closed | new pods | all pods |
| Authentication gets stricter | as before | new rules, for all pods | new rules |
| Authentication gets looser, or just different | as before | as before | new rules |
| New private path under a public parameter | carved out | carved out | carved out |
| Parameter with a wider format | old format | old format to all pods, the rest to new ones | new format |

What closes access applies as soon as the new document can be read. What opens it waits for a ready
pod. A revocation waits too, or a release that never starts would take down a working endpoint.

- **Failed release.** The new version never gets ready: nothing opens, the old endpoints stay.
- **Overlapping releases.** Three or more versions follow the same rules.
- **No ready pod at all.** The routes stay and the gateway answers 503.
- **A version whose document cannot be read** opens nothing. The last one read from it is used, if any.
- **Controller stopped.** Routes stay as they are: unchanged endpoints work, new ones appear and removed
  ones disappear when it is back.
- **`maxRemovalPercent`** still holds back a release that loses too many endpoints.

`openapi-autoroute plan --live` shows the versions and which endpoints go to only some of them.

## How it is done

For an endpoint that not every version has, the controller creates a Service that selects one version
only, waits until it has an address, adds a separate `HTTPRoute`, and removes the endpoint from its old
route once the gateway has accepted the new one. A route about to be deleted is emptied first (it then
matches only `/.well-known/autoroute-retired`), because Envoy drops the backend before the route. Those Services go away a minute after the last route
stops using them. Changes of pods and Services start a cycle at once, without waiting for `interval`.

## When versions are not visible

Routing by version needs Deployments, `spec.path`, network access from the controller to the **pods**, and the permissions the chart
grants when `rollout.byVersion` is on.

Otherwise (`spec.url`, StatefulSets, pods without the `pod-template-hash` label, missing permissions) the controller says so in the log
and treats the service as a whole:

- every endpoint goes to all pods;
- a change that opens something waits for `settle` (5 minutes), and starts again if an old document shows up. Set it longer than your
  slowest rollout;
- `removal.policy: drain` works like `delayed`.

With several Deployments behind one Service there is no target: every endpoint goes to the versions that have it, and a path private
in one of them stays closed there.

## The readiness gate

The controller usually reads the new document between the start of a pod and its first request, but
nothing guarantees it. For that moment a path that became private, or a new private path under a
public parameter, may be reachable on the first new pod, and a removed endpoint may answer 404. With
seven releases at once on a busy laptop this lasted between 0 and 2.6 seconds (`make rollout`). A
[readiness gate](https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/#pod-readiness-gate)
closes the gap: a new pod gets no traffic until its routes are in place.

1. In the configuration, for all services or one:

   ```yaml
   # config.yaml
   defaults:
     rollout: {readinessGate: true}
   ```

2. **Then**, in the Deployment of the service:

   ```yaml
   spec:
     template:
       spec:
         readinessGates:
           - conditionType: autoroute.twoojoo.github.io/routes-ready
   ```

The price: **with the gate, no new pod becomes ready while the controller is down**. That stops
releases, and also the replacement of pods after a node failure or a scale-up. Run
[two replicas](install.md#one-replica-or-two) of the controller.

To give it up, remove the gate from the Deployment first, then from the configuration.

If the document cannot be read or the gateway refuses a route, the pod keeps waiting and gets an event
with the reason (`kubectl describe pod`); `autoroute_gated_pods` counts them.

The controller opens the gate when the gateway has accepted the routes, plus two seconds for the proxies
to receive them. Gateway API has no way to tell when they have.

## What you still need

- **Graceful shutdown.** A pod that stops at once drops requests, whatever the routes say. Add
  `lifecycle: {preStop: {sleep: {seconds: 5}}}` and finish open requests on `SIGTERM`.
- **More than an instant between versions.** If all old pods vanish at the very moment the first new one gets
  ready, an endpoint whose path changed (`/{id}` before, `/a` now) may be missing until the gateway catches up.
- **Compatible requests.** Same path, different body: the gateway cannot tell the versions apart.
- When the last pod of a version goes, the endpoints that only it had may fail for a moment (503, or no answer)
  before they close: up to 0.4 s in our tests. With three versions at once, this can touch an endpoint that two of them have.
- Policies that attach to a Service by name (such as `BackendTLSPolicy`) or to a route by name do not cover the
  temporary ones. Attach them to the Gateway, or select routes by label.
- A `NetworkPolicy` that lets the controller in must select the pods, as they are reached directly.
