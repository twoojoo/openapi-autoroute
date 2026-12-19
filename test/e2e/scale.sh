#!/usr/bin/env bash
# How large documents behave on a real gateway: are all the paths right, how
# long until a change is live, what it costs Envoy in memory and latency.
#
#   test/e2e/scale.sh                  generated documents
#   POLICIES=1 test/e2e/scale.sh       with a token and a rate limit on everything
#   SPEC=openapi.json test/e2e/scale.sh   also your own, with random markings
set -euo pipefail
cd "$(dirname "$0")/../.."
NODE=openapi-autoroute-scale
LIMITS=${POLICIES:-}
. test/e2e/lib.sh
go build -o "$DEV/probe" ./test/e2e/probe
probe() { "$DEV/probe" "$@"; }

kubectl -n shop delete httproute foreign frontend >/dev/null
# The baseline: one prefix for everything, on another host
kubectl apply -f - >/dev/null <<'Y'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: baseline, namespace: shop}
spec:
  parentRefs: [{name: public, namespace: gateways}]
  hostnames: [baseline.example.com]
  rules: [{backendRefs: [{name: orders, port: 80}]}]
Y
cat > "$DEV/scale.yaml" <<'Y'
config:
  interval: 2s
  defaults: {parentRefs: [{name: public, namespace: gateways}], hostnames: [api.example.com], removal: {policy: immediate}, maxRemovalPercent: 100}
  services: [{name: orders, namespace: shop, port: 80, spec: {path: /openapi.json}, denyPrefixes: [/]}]
Y
if [ -n "${POLICIES:-}" ]; then
  backing; TOKEN=$(token sub=alice); export TOKEN
  limited() { # PROFILE: everything wants a token and is counted
    cat > "$DEV/scale.yaml" <<Y
config:
  interval: 2s
  auth: {oauth: {jwt: {issuer: "https://id.example.com", audiences: [shop], jwks: {uri: "http://idp.shop.svc/jwks", cache: 1h}}}}
  rateLimits:
    minute: {requests: 10000000, per: minute, by: user}
    daily: {requests: 10000000, per: day, by: user}
  defaults: {parentRefs: [{name: public, namespace: gateways}], hostnames: [api.example.com], removal: {policy: immediate}, maxRemovalPercent: 100}
  services: [{name: orders, namespace: shop, port: 80, spec: {path: /openapi.json}, denyPrefixes: [/], auth: {enabled: true}, rateLimit: $1, rules: [{path: /**, auth: oauth}]}]
Y
  }
  limited minute
fi
memory() { # of a container, in MiB
  docker exec $NODE crictl stats -o json | python3 -c '
import json,sys
print(sum(int(s["memory"]["workingSetBytes"]["value"]) for s in json.load(sys.stdin)["stats"] if s["attributes"]["metadata"]["name"]==sys.argv[1])>>20, "MiB")' "$1"
}
report() { # TITLE FILE
  step "$1"
  publish < "$2"
  local out
  if out=$(probe check "$IP:$PORT" api.example.com "$2" 90s 2>&1); then ok "$out"; else bad "$out"; return; fi
  echo "      routes: $(kubectl -n shop get httproute -l app.kubernetes.io/managed-by=openapi-autoroute --no-headers | wc -l), longest expression: $(kubectl -n shop get httproute -o json | python3 -c '
import json,sys
print(max(len(m["path"]["value"]) for r in json.load(sys.stdin)["items"] for u in r["spec"]["rules"] for m in u.get("matches",[])))')"
  if out=$(probe load "$IP:$PORT" baseline.example.com "$2" "" 6s 2>&1); then echo "      one prefix: $out"; else bad "$out"; fi
  if out=$(probe load "$IP:$PORT" api.example.com "$2" "" 6s 2>&1); then echo "      autoroute:  $out"; else bad "$out"; fi
  echo "      memory: envoy $(memory envoy), envoy gateway $(memory envoy-gateway), controller $(memory controller)"
}
echo "memory at start: envoy $(memory envoy), envoy gateway $(memory envoy-gateway)"
probe gen 24 > "$DEV/s24.json"; publish < "$DEV/s24.json"
deploy() { helm upgrade --install oa charts/openapi-autoroute -n autoroute --create-namespace \
  --set image.repository=${IMG%:*},image.tag=${IMG#*:},podAnnotations.t="t$RANDOM" -f "$DEV/scale.yaml" --wait --timeout 2m >/dev/null; }
deploy
if [ -n "${POLICIES:-}" ]; then
  for n in 300 1000; do probe gen $n > "$DEV/s$n.json"; report "$n operations, one shared policy" "$DEV/s$n.json"; done
  publish < "$DEV/s24.json"; limited daily; deploy
  for n in ${DAILY:-300 1000}; do report "$n operations, a lasting counter each" "$DEV/s$n.json"; done
  SIZES=''
fi
for n in ${SIZES-24 250 1000 3000}; do probe gen $n > "$DEV/s$n.json"; report "$n operations" "$DEV/s$n.json"; done
if [ -n "${SPEC:-}" ]; then probe mark "$SPEC" > "$DEV/own.json"; report "your document" "$DEV/own.json"; rm "$DEV/own.json"; fi

step "controller log"
log --tail=200 | grep -vE '"routes updated"|"starting"' | cut -c1-400 || echo clean
echo; [ $fails = 0 ] && echo "all passed" || { echo "$fails failed"; exit 1; }
