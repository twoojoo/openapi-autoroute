#!/usr/bin/env bash
# End-to-end test: a throwaway k3s cluster in Docker with Envoy Gateway, two
# services and the real chart. Requests go through the gateway.
#
#   test/e2e/run.sh            create, test, delete
#   KEEP=1 test/e2e/run.sh     leave the cluster running (or reuse it)
set -euo pipefail
cd "$(dirname "$0")/../.."

. test/e2e/lib.sh

step "first publication"
publish < test/e2e/orders.json
install
within 60 200 /orders/7
expect 200 /orders
expect 200 /orders/mine
expect 404 /orders POST
expect 404 /orders/export
expect 404 /orders/Export
expect 404 /orders/%65xport
expect 404 '/orders/export;v=1'
expect 404 /orders/export.json
expect 404 /orders/x/../export
expect 404 /orders//export
# Envoy Gateway redirects escaped slashes to the decoded path, then refuses it
expect 307 /orders/a%2F..%2Fexport
expect 404 /orders/a/../export
expect 404 /internal/health
expect 404 /openapi.json
expect 200 /orders/exports
expect 200 /orders/7 OPTIONS
expect 200 /ws/anything
expect 200 /products/shoes
expect 404 /products/shoes GET other.example.com

step "everything else on a host with a frontend"
expect 200 /any/page GET app.example.com
expect 200 /orders/7 GET app.example.com
expect 404 /orders/export GET app.example.com
expect 404 /orders/7/unknown GET app.example.com
expect 404 /orders/7 DELETE app.example.com
expect 404 /internal/health GET app.example.com
expect 200 /orders-of-the-day GET app.example.com
kubectl -n shop delete httproutefilter autoroute-orders-deny >/dev/null
end=$((SECONDS+20)); until kubectl -n shop get httproutefilter autoroute-orders-deny >/dev/null 2>&1 || [ $SECONDS -ge $end ]; do sleep 0.5; done
sleep 2; expect 404 /orders/export GET app.example.com

step "timeouts"
expect 200 '/orders/7?sleep=2s'
expect 504 '/orders/7?sleep=5s'     # timeouts.request: 4s
expect 200 '/live/x?sleep=5s'       # its own: 0s, no limit

step "upload"
head -c 104857600 /dev/zero > "$DEV/upload"
got=$(curl -s -m 60 -H 'Host: api.example.com' -F "file=@$DEV/upload" "http://$IP:$PORT/orders/upload?sleep=1s"); rm "$DEV/upload"
[ "${got##* }" -gt 104857600 ] && ok "100 MB received: $got" || bad "upload: $got"
expect 404 /orders/export POST

step "websocket"
go build -o "$DEV/probe" ./test/e2e/probe
"$DEV/probe" ws "$IP:$PORT" api.example.com /live/socket 8s && ok "open for 8s, no limit" || bad "websocket on /live"
"$DEV/probe" ws "$IP:$PORT" api.example.com /ws/socket 8s && ok "open for 8s, past the 4s request timeout" || bad "websocket on /ws"
"$DEV/probe" ws "$IP:$PORT" api.example.com /live/socket 45s > "$DEV/ws.log" 2>&1 & WS=$!  # across the changes below

step "nothing to do means no writes"
v() { kubectl get httproute -A -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion} {end}' -l app.kubernetes.io/managed-by=openapi-autoroute; }
a=$(v); sleep 7; b=$(v)
g() { kubectl get httproute -A -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.generation} {end}' -l app.kubernetes.io/managed-by=openapi-autoroute; }
[ "$a" = "$b" ] && ok "routes untouched ($(g))" || bad "routes rewritten: $a -> $b"
kubectl get httproute -n shop -o json | grep -q '"reason": "Accepted"' && ok "accepted by the gateway" || bad "not accepted"

step "additions, removals, revocations"
sed 's#"/orders/mine"#"/orders/new-path"#' test/e2e/orders.json > "$DEV/v2.json"
sed 's#"/orders": {"get": {"x-autoroute-expose": true}#"/orders": {"get": {"x-autoroute-expose": false}#; s#"/orders/{id}"#"/returns/{id}"#' "$DEV/v2.json" > "$DEV/v3.json"
publish < "$DEV/v2.json"
within 8 200 /orders/new-path
expect 200 /orders/mine            # matched by /orders/{id} anyway
publish < "$DEV/v3.json"
within 8 200 /returns/7
within 5 404 /orders               # still documented, now private: at once
expect 200 /orders/7               # gone from the document: kept for 15s
within 30 404 /orders/7

wait $WS && ok "websocket open while the routes changed ($(cat "$DEV/ws.log"))" || bad "websocket dropped: $(cat "$DEV/ws.log")"

step "rollout: old and new documents in turn"
sed 's#"/orders": {"get": {"x-autoroute-expose": false}#"/orders": {"get": {"x-autoroute-expose": true}#' "$DEV/v3.json" > "$DEV/v4.json"
leaked=0
for _ in 1 2 3 4 5; do
  for v in v4 v3; do publish < "$DEV/$v.json"; for _ in 1 2 3 4 5; do sleep 0.6; [ "$(code /orders)" = 404 ] || leaked=1; done; done
done
[ $leaked = 0 ] && ok "a revoked path never came back" || bad "a revoked path came back"
publish < "$DEV/v4.json"; sleep 6
expect 404 /orders
within 20 200 /orders
publish < "$DEV/v3.json"
within 5 404 /orders

step "broken document, service down, controller down"
echo '<html>oops</html>' | publish; sleep 4
expect 200 /returns/7
log --tail=50 | grep -q 'document not usable' && ok "the problem is logged" || bad "not logged"
publish < "$DEV/v3.json"
kubectl -n autoroute scale deploy/oa-openapi-autoroute --replicas=0 >/dev/null
kubectl -n autoroute wait --for=delete pod -l app.kubernetes.io/name=openapi-autoroute --timeout=60s >/dev/null 2>&1 || true
expect 200 /returns/7
expect 200 /products/shoes

step "restart in the middle of a grace period"
publish < test/e2e/orders.json
kubectl -n autoroute scale deploy/oa-openapi-autoroute --replicas=1 >/dev/null
within 40 200 /orders/7
expect 200 /returns/7
kubectl -n autoroute delete pod -l app.kubernetes.io/name=openapi-autoroute --wait >/dev/null
within 45 404 /returns/7
expect 200 /orders/7

step "routes of others"
kubectl get httproute -n shop foreign >/dev/null && ok "left alone" || bad "deleted"
log --tail=200 | grep -q 'shop/foreign already sends everything' && ok "wider route reported" || bad "wider route not reported"

step "manual removal and prune"
install --set config.defaults.removal.policy=manual
publish < "$DEV/v3.json"
within 30 200 /returns/7
sleep 20; expect 200 /orders/7
cli prune --namespace autoroute --instance oa --service orders | grep -q 'GET /orders/{id}' && ok "prune lists" || bad "prune does not list"
expect 200 /orders/7
cli prune --namespace autoroute --instance oa --service orders --yes >/dev/null
within 10 404 /orders/7

step "configuration reload without restart"
pod=$(kubectl -n autoroute get pod -l app.kubernetes.io/name=openapi-autoroute -o name)
kubectl -n autoroute get cm oa-openapi-autoroute -o yaml | sed "/resourceVersion:\|uid:\|creationTimestamp:/d" | sed 's#- /internal/\*\*#- /returns/**#' | kubectl apply --server-side --force-conflicts --field-manager=helm -f - >/dev/null
within 120 404 /returns/7
[ "$pod" = "$(kubectl -n autoroute get pod -l app.kubernetes.io/name=openapi-autoroute -o name)" ] && ok "same pod" || bad "restarted"

step "two replicas"
install --set replicas=2
sed 's#"/orders/mine"#"/orders/two"#' test/e2e/orders.json | publish
within 40 200 /orders/7
kubectl -n autoroute get lease autoroute-oa -o jsonpath='{.spec.holderIdentity}' | grep -q oa- && ok "one leader" || bad "no leader"
kubectl -n autoroute delete pod "$(kubectl -n autoroute get lease autoroute-oa -o jsonpath='{.spec.holderIdentity}')" >/dev/null
publish < "$DEV/v3.json"
within 40 200 /returns/7

step "metrics"
metrics() { # of the leader: for a moment there is none, then its first cycle has to finish
  local pod; pod=$(kubectl -n autoroute get lease autoroute-oa -o jsonpath='{.spec.holderIdentity}')
  [ -n "$pod" ] && kubectl get --raw "/api/v1/namespaces/autoroute/pods/$pod:8080/proxy/metrics" 2>/dev/null \
    | grep -E '^autoroute_(endpoints|spec_up|rejected_routes|errors_total)'
}
end=$((SECONDS+30)); until metrics; do [ $SECONDS -lt $end ] || { bad "no metrics"; break; }; sleep 0.5; done

step "largest routes against old and new Gateway API definitions"
cat > "$DEV/big.yaml" <<'Y'
defaults: {parentRefs: [{name: public, namespace: gateways}], hostnames: [api.example.com], preflight: false}
services: [{name: big, namespace: shop, port: 80, spec: {path: /o}}]
Y
{ printf '{"openapi":"3.0.0","paths":{'
  for i in $(seq 300); do [ "$i" = 1 ] || printf ,; printf '"/p%s/{id}":{"get":{"x-autoroute-expose":true}}' "$i"; done
  printf '}}'; } > "$DEV/big.json"
cli plan --config "$DEV/big.yaml" --spec big="$DEV/big.json" -o yaml > "$DEV/big-routes.yaml"
kubectl delete validatingadmissionpolicy,validatingadmissionpolicybinding --all >/dev/null 2>&1 || true
for v in v1.2.1 v1.7.0; do
  dir=$(go mod download -json "sigs.k8s.io/gateway-api@$v" | sed -n 's/.*"Dir": "\(.*\)".*/\1/p')
  kubectl replace -f "$dir/config/crd/standard/gateway.networking.k8s.io_httproutes.yaml" >/dev/null
  sleep 3
  got=$(kubectl get crd httproutes.gateway.networking.k8s.io -o jsonpath='{.metadata.annotations.gateway\.networking\.k8s\.io/bundle-version}')
  if n=$(kubectl apply --server-side --dry-run=server -f "$DEV/big-routes.yaml" 2>&1) && [ "$got" = "$v" ]; then
    ok "$v accepts $(grep -c serverside <<< "$n") routes"; else bad "$got (wanted $v): $n"; fi
done

echo; [ $fails = 0 ] && echo "all passed" || { echo "$fails failed"; log --tail=40; exit 1; }
