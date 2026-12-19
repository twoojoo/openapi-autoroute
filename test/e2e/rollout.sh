#!/usr/bin/env bash
# Releases under constant traffic, in a throwaway cluster. Every scenario has
# its own service and host, so most of them run at the same time.
#
#   test/e2e/rollout.sh           create, test, delete
#   KEEP=1 test/e2e/rollout.sh    leave the cluster running (or reuse it)
#   ONLY="normal strict" ...      only these scenarios (also crash)
set -euo pipefail
cd "$(dirname "$0")/../.."
NODE=${NODE:-openapi-autoroute-rollout}
LIMITS=1
. test/e2e/lib.sh
go build -o "$DEV/probe" ./test/e2e/probe
LOGS=$DEV/rollout; rm -rf "$LOGS"; mkdir -p "$LOGS"

PLAIN="normal revoke failed overlap undone socket absent unlock"
GATED="strict held crash lock"
REPLICAS=4

# document PATH...: "-" in front means private, "+" that it wants a token
document() {
  local out='' p x a
  for p in "$@"; do
    a='[]'; [ "${p#+}" = "$p" ] || { a='[{"oauth":[]}]'; p=${p#+}; }
    x=true; [ "${p#-}" = "$p" ] || { x=false; p=${p#-}; }
    out+="${out:+,}\"$p\":{\"get\":{\"x-autoroute-expose\":$x,\"security\":$a}}"
  done
  printf '{"openapi":"3.0.0","paths":{%s}}' "$out"
}
release() { # SERVICE VERSION ENV PATH...
  local s=$1 v=$2 env=$3 gates='[]'; shift 3
  case " $GATED " in *" $s "*) gates='[{conditionType: autoroute.twoojoo.github.io/routes-ready}]';; esac
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: $s, namespace: shop}
spec:
  replicas: $REPLICAS
  selector: {matchLabels: {app: $s}}
  strategy: {rollingUpdate: {maxSurge: 1, maxUnavailable: 0}}
  template:
    metadata: {labels: {app: $s}}
    spec:
      readinessGates: $gates
      containers:
        - name: app
          image: $APP
          imagePullPolicy: IfNotPresent
          env:
            - {name: VERSION, value: $v}
            - {name: START, value: 1s}
            - {name: DOC, value: '$(document "$@")'}
            $env
          ports: [{name: http, containerPort: 8080}]
          readinessProbe: {httpGet: {path: /ready, port: http}, periodSeconds: 1}
          lifecycle: {preStop: {sleep: {seconds: 5}}}
---
apiVersion: v1
kind: Service
metadata: {name: $s, namespace: shop}
spec:
  selector: {app: $s}
  ports: [{port: 80, targetPort: http}]
YAML
}
done_() { kubectl -n shop rollout status "deploy/$1" --timeout=150s >/dev/null; }
gone() { # SERVICE: only one version left, also of pods shutting down
  until [ "$(kubectl -n shop get pods -l "app=$1" -o jsonpath='{range .items[*]}{.metadata.labels.pod-template-hash}{"\n"}{end}' | sort -u | wc -l)" = 1 ]; do sleep 0.5; done; sleep 2
}
watch_() { # SERVICE KIND:PATH...
  local s=$1; shift
  "$DEV/probe" watch "$IP:$PORT" "$s.example.com" "$@" >"$LOGS/$s.txt" 2>&1 & WATCH=$!; sleep 1
}
judge() { # SERVICE WATCHER
  kill -INT "$2"
  if wait "$2"; then ok "$1"; else bad "$1"; fi
  sed 's/^/        /' "$LOGS/$1.txt"
}
scenario() { # NAME: runs in a subshell, its verdict comes later
  ( fails=0; trap - EXIT; "s_$1"; exit "$fails" ) >"$LOGS/$1.out" 2>&1 & JOBS+=("$1:$!")
}
collect() {
  local j
  for j in "${JOBS[@]}"; do wait "${j#*:}" || fails=$((fails+1)); cat "$LOGS/${j%%:*}.out"; done; JOBS=()
}
JOBS=()

step "the services"
for s in $PLAIN $GATED; do
  extra=(); [ "$s" = lock ] && extra=(/guarded); [ "$s" = unlock ] && extra=(+/guarded)
  release "$s" v1 "" /same /items/'{id}' /old /revoked "${extra[@]}" &
done; backing; wait $(jobs -p) || true
ALICE=$(token sub=alice)
{
  echo 'config:'
  echo '  interval: 30s'
  echo '  defaults: {parentRefs: [{name: public, namespace: gateways}], maxRemovalPercent: 100}'
  echo '  auth: {oauth: {jwt: {issuer: "https://id.example.com", audiences: [shop], jwks: {uri: "http://idp.shop.svc/jwks"}}}}'
  echo '  rateLimits: {daily: {requests: 1000000, per: day, by: user}}'
  echo '  services:'
  for s in $PLAIN $GATED; do
    g=false; case " $GATED " in *" $s "*) g=true;; esac
    echo "    - {name: $s, namespace: shop, port: 80, hostnames: [$s.example.com], spec: {path: /openapi.json}, rollout: {readinessGate: $g}, $(case $s in lock|unlock) echo 'auth: {enabled: true}, rateLimit: daily';; *) echo 'extraPaths: [{type: PathPrefix, value: /live, timeouts: {request: 0s}}]';; esac)}"
  done
} > "$DEV/rollout-values.yaml"
controller() { # HELM ARGUMENTS
  helm upgrade --install oa charts/openapi-autoroute -n autoroute --create-namespace \
    --set image.repository=${IMG%:*},image.tag=${IMG#*:},podAnnotations.t="t$RANDOM" -f "$DEV/rollout-values.yaml" "$@" --wait --timeout 2m >/dev/null
}
controller
for s in $PLAIN $GATED; do done_ "$s" || { bad "$s never got ready"; log --tail=20; exit 1; }; done
for s in $PLAIN $GATED; do
  end=$((SECONDS+60)); until [ "$(code /revoked GET "$s.example.com")" = 200 ] || [ $SECONDS -ge $end ]; do sleep 0.3; done
  expect 200 /revoked GET "$s.example.com"
done

# What a release changes: /old goes, /new comes, /revoked becomes private, and
# /items/export is private but looks like /items/{id}.
V2=(/same '/items/{id}' /new -/items/export)

s_normal() {
  watch_ normal always:/same always:/items/7 opens:/new closes~:/old
  release normal v2 "" "${V2[@]}" /revoked; done_ normal; gone normal; judge normal $WATCH
}
s_revoke() { # without the gate this is measured (~), not guaranteed
  watch_ revoke always:/same closes~:/revoked
  release revoke v2 "" "${V2[@]}" -/revoked; done_ revoke; gone revoke; judge revoke $WATCH
}
s_strict() { # with the gate nothing private ever answers
  watch_ strict always:/same always:/items/7 opens:/new closes:/old closes:/revoked
  release strict v2 "" "${V2[@]}" -/revoked; done_ strict; gone strict; judge strict $WATCH
}
# The service answers 403 when its own document wants a token and none came.
s_lock() { # open, then not: with a token nothing changes, without it closes
  TOKEN=$ALICE watch_ lock always:/same locks:/guarded; local with=$WATCH
  "$DEV/probe" watch "$IP:$PORT" lock.example.com always:/same closes:/guarded >"$LOGS/lock-anonymous.txt" 2>&1 & local without=$!; sleep 1
  release lock v2 "" "${V2[@]}" /revoked +/guarded; done_ lock; gone lock
  judge lock "$with"; judge lock-anonymous $without
}
s_unlock() { # the other way round: open only when no pod counts on the gateway
  TOKEN=$ALICE watch_ unlock always:/same always:/guarded; local with=$WATCH
  "$DEV/probe" watch "$IP:$PORT" unlock.example.com always:/same opens:/guarded >"$LOGS/unlock-anonymous.txt" 2>&1 & local without=$!; sleep 1
  release unlock v2 "" "${V2[@]}" /revoked /guarded; done_ unlock; gone unlock; sleep 5
  judge unlock "$with"; judge unlock-anonymous $without
}
s_failed() { # never ready, then undone
  watch_ failed always:/same always:/items/7 always:/old always:/revoked never:/new
  release failed v2 "- {name: BROKEN, value: 'yes'}" "${V2[@]}" -/revoked; sleep 15
  kubectl -n shop rollout undo deploy/failed >/dev/null; done_ failed; gone failed; judge failed $WATCH
}
s_undone() { # rolled back half way: /new comes and goes
  watch_ undone always:/same always~:/old
  release undone v2 "" "${V2[@]}" /revoked
  until [ "$(code /new GET undone.example.com)" = 200 ]; do sleep 0.2; done
  kubectl -n shop rollout undo deploy/undone >/dev/null; done_ undone; gone undone
  [ "$(code /new GET undone.example.com)" = 404 ] && ok "undone: /new closed again" || bad "undone: /new still open"
  judge undone $WATCH
}
s_overlap() { # a third version before the second is everywhere
  watch_ overlap always:/same always:/items/7 opens:/new opens:/newer closes~:/old
  release overlap v2 "" "${V2[@]}" /revoked
  until [ "$(code /new GET overlap.example.com)" = 200 ]; do sleep 0.2; done
  release overlap v3 "" "${V2[@]}" /newer; done_ overlap; gone overlap; judge overlap $WATCH
}
s_socket() { # an open WebSocket follows its pod, not the routes
  "$DEV/probe" ws "$IP:$PORT" socket.example.com /live/x 14s & local ws=$!
  sleep 1
  release socket v2 "- {name: BROKEN, value: 'yes'}" "${V2[@]}"; sleep 10
  if wait $ws; then ok "socket: open while routes and pods changed"; else bad "socket: dropped"; fi
}

step "releases with the controller running"
# Kept in .dev/rollout: the cluster soon forgets them.
log -f >"$LOGS/controller.log" 2>&1 & STREAMS=$!
kubectl -n envoy-gateway-system logs -f -c envoy -l gateway.envoyproxy.io/owning-gateway-name=public --tail=1 >"$LOGS/envoy.log" 2>&1 & STREAMS+=" $!"
# In two waves: nine releases at once keep a small machine so busy that what is
# measured is the machine.
for wave in "normal revoke strict failed undone overlap socket" "lock unlock"; do
  for s in $wave; do [[ " ${ONLY:-$wave} " != *" $s "* ]] || scenario "$s"; done; collect
done
kill $STREAMS 2>/dev/null || true
kubectl get --raw "/api/v1/namespaces/autoroute/pods/$(kubectl -n autoroute get pod -l app.kubernetes.io/instance=oa -o jsonpath='{.items[0].metadata.name}'):8080/proxy/metrics" \
  | awk '/^autoroute_cycle_duration_seconds_(bucket|sum|count)/ {printf "%s ", $0} END {print ""}' | sed 's/autoroute_cycle_duration_seconds_//g' || true

# The leader freezes, as when its node dies: it does not give up its lease.
# Later it wakes up, still convinced to be the leader.
leader() { kubectl -n autoroute get lease autoroute-oa -o jsonpath='{.spec.holderIdentity}'; }
signal() { # SIGNAL POD
  local id; id=$(docker exec $NODE crictl ps -q --label "io.kubernetes.pod.name=$2")
  docker exec $NODE kill "-$1" "$(docker exec $NODE crictl inspect "$id" | python3 -c 'import json,sys; print(json.load(sys.stdin)["info"]["pid"])')"
}
if [[ " ${ONLY:-crash} " = *" crash "* ]]; then
  step "the leader of two freezes during a release with the gate"
  controller --set replicas=2
  until [ -n "$(leader)" ]; do sleep 0.5; done; sleep 2; old=$(leader)
  watch_ crash always:/same always:/items/7 opens:/new closes:/old closes:/revoked
  signal STOP "$old"; t=$SECONDS
  release crash v2 "" "${V2[@]}" -/revoked
  until [ "$(leader)" != "$old" ] || [ $((SECONDS-t)) -gt 60 ]; do sleep 0.5; done
  [ "$(leader)" != "$old" ] && ok "crash: the other took over after $((SECONDS-t))s" || bad "crash: no new leader"
  signal CONT "$old"
  done_ crash && ok "crash: the release went on" || bad "crash: the release is stuck"
  gone crash; judge crash $WATCH
  until [ "$(kubectl -n autoroute get pod "$old" -o jsonpath='{.status.containerStatuses[0].restartCount}')" != 0 ] || [ $((SECONDS-t)) -gt 120 ]; do sleep 1; done
  [ "$(kubectl -n autoroute get pod "$old" -o jsonpath='{.status.containerStatuses[0].restartCount}')" != 0 ] && [ "$(leader)" != "$old" ] \
    && ok "crash: the old leader stepped down" || bad "crash: two leaders"
fi
[ -z "${ONLY:-}" ] || exit "$fails"

step "a release with the controller stopped"
kubectl -n autoroute scale deploy/oa-openapi-autoroute --replicas=0 >/dev/null
kubectl -n autoroute wait --for=delete pod -l app.kubernetes.io/instance=oa --timeout=60s >/dev/null 2>&1 || true
watch_ absent always:/same; A=$WATCH
watch_ held always:/same always:/items/7 always:/old always:/revoked never:/new never:/nothing; H=$WATCH
release absent v2 "" "${V2[@]}" & release held v2 "" "${V2[@]}" -/revoked; wait $!
done_ absent; sleep 5
[ "$(kubectl -n shop get deploy held -o jsonpath='{.status.updatedReplicas}')" = 1 ] && ok "held: new pods wait for their routes" || bad "held: went on without routes"
judge held $H
kubectl -n autoroute scale deploy/oa-openapi-autoroute --replicas=1 >/dev/null
end=$((SECONDS+60)); until [ "$(code /new GET absent.example.com)" = 200 ] || [ $SECONDS -ge $end ]; do sleep 0.3; done
expect 200 /new GET absent.example.com
judge absent $A
done_ held && ok "held: finished once the controller was back" || bad "held: stuck"
expect 200 /new GET held.example.com
expect 404 /revoked GET held.example.com

step "nothing left behind"
end=$((SECONDS+100));
# One version of "socket" never gets ready: what it needs may stay.
until [ "$(kubectl -n shop get svc -l 'app.kubernetes.io/managed-by=openapi-autoroute,autoroute.twoojoo.github.io/service!=socket' -o name | wc -l)" = 0 ] || [ $SECONDS -ge $end ]; do sleep 1; done
n=$(kubectl -n shop get svc -l 'app.kubernetes.io/managed-by=openapi-autoroute,autoroute.twoojoo.github.io/service!=socket' -o name | wc -l)
[ "$n" = 0 ] && ok "no temporary services" || bad "$n temporary services left"
log | grep -E '"level":"(WARN|ERROR)"' | cut -c1-300 | sort | uniq -c | sort -rn | head -15 || true

printf '\n%s\n' "$([ $fails = 0 ] && echo PASSED || echo "$fails FAILED")"
[ $fails = 0 ]
