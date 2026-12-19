#!/usr/bin/env bash
# Authentication and rate limits on a real gateway, with Redis. One service has
# every kind of endpoint; the test app is also its identity provider.
#
#   test/e2e/policies.sh               create, test, delete
#   EG=v1.10.1 test/e2e/policies.sh    another Envoy Gateway
#   KEEP=1 test/e2e/policies.sh        leave the cluster running (or reuse it)
set -euo pipefail
cd "$(dirname "$0")/../.."
EG=${EG:-v1.7.5}
NODE=${NODE:-openapi-autoroute-policies}
REDIS=redis:7-alpine IMAGES=redis:7-alpine
docker image inspect $REDIS >/dev/null 2>&1 || docker pull -q $REDIS >/dev/null
EG_ARGS=(--set config.envoyGateway.rateLimit.backend.type=Redis --set config.envoyGateway.rateLimit.backend.redis.url=redis.shop.svc:6379
  --set config.envoyGateway.rateLimit.timeout=1s)  # by default 20ms, after which a request is not counted
. test/e2e/lib.sh
TMP=$DEV/$NODE; mkdir -p "$TMP"

# req STATUS PATH [CURL ARGUMENTS]: one request, its status and headers
H=$TMP/headers
ask() { local p=$1; shift; curl -s -o /dev/null -D "$H" -m 8 --path-as-is -H 'Host: api.example.com' -w '%{http_code}' "$@" "http://$IP:$PORT$p" || true; }
req() { local want=$1 p=$2 got; shift 2; got=$(ask "$p" "$@"); if [ "$got" = "$want" ]; then ok "$want ${p:0:40} $(name "$@")"; else bad "${p:0:40} $(name "$@"): got $got, want $want"; fi; }
name() { printf '%s ' "$@" | sed -E 's/(Bearer )[^ ]{12}[^ ]*/\1.../g; s/((Cookie: |state=)[^ ]{8})[^ ]*/\1.../g' | cut -c1-90; }
header() { tr -d '\r' < "$H" | sed -n "s/^$1: //Ip" | head -1; }
has() { if [ "$(header "$1")" = "$2" ]; then ok "      $1: ${2:-(none)}"; else bad "      $1: got '$(header "$1")', want '$2'"; fi; }
soon() { # SECONDS STATUS PATH [CURL ARGUMENTS]
  local end=$((SECONDS+$1)) want=$2 p=$3 got; shift 3
  while got=$(ask "$p" "$@"); [ "$got" != "$want" ]; do
    [ $SECONDS -lt $end ] || { bad "$p: still $got, want $want"; return; }; sleep 0.3; done; ok "$want $p in time"
}
token() { curl -fs --retry 20 --retry-connrefused --retry-delay 1 "http://$IP:$IDP/token?iss=https://id.example.com&aud=shop&$1"; }
count() { kubectl -n shop get securitypolicy,backendtrafficpolicy -l app.kubernetes.io/managed-by=openapi-autoroute -o name | wc -l; }

step "redis, identity provider, secrets"
kubectl apply -f - >/dev/null <<Y
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis, namespace: shop}
spec:
  selector: {matchLabels: {app: redis}}
  template:
    metadata: {labels: {app: redis}}
    spec: {containers: [{name: redis, image: $REDIS, imagePullPolicy: IfNotPresent, ports: [{containerPort: 6379}]}]}
---
apiVersion: v1
kind: Service
metadata: {name: redis, namespace: shop}
spec: {selector: {app: redis}, ports: [{port: 6379}]}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: idp, namespace: shop}
spec:
  selector: {matchLabels: {app: idp}}
  template:
    metadata: {labels: {app: idp}}
    spec: {containers: [{name: app, image: "$APP", imagePullPolicy: IfNotPresent, env: [{name: IDP, value: "1"}], ports: [{containerPort: 8080}], readinessProbe: {httpGet: {path: /ready, port: 8080}, periodSeconds: 1}}]}
---
apiVersion: v1
kind: Service
metadata: {name: idp, namespace: shop}
spec: {type: NodePort, selector: {app: idp}, ports: [{port: 80, targetPort: 8080}]}
---
apiVersion: v1
kind: Secret
metadata: {name: partners, namespace: shop}
stringData: {alice: key-of-alice, bob: key-of-bob}
---
apiVersion: v1
kind: Secret
metadata: {name: staff, namespace: shop}
stringData: {.htpasswd: "carol:{SHA}$(printf secret | openssl dgst -sha1 -binary | base64)"}
---
apiVersion: v1
kind: Secret
metadata: {name: oidc, namespace: shop}
stringData: {client-secret: whatever}
Y
kubectl -n shop rollout status deploy/redis deploy/idp --timeout=2m >/dev/null 2>&1 || { kubectl -n shop rollout status deploy/redis --timeout=2m; kubectl -n shop rollout status deploy/idp --timeout=2m; } >/dev/null
kubectl -n envoy-gateway-system rollout status deploy/envoy-ratelimit --timeout=3m >/dev/null
IDP=$(kubectl -n shop get svc idp -o jsonpath='{.spec.ports[0].nodePort}')

cat > "$TMP/values.yaml" <<'Y'
config:
  interval: 2s
  auth:
    oauth: {jwt: {issuer: "https://id.example.com", audiences: [shop], jwks: {uri: "http://idp.shop.svc/jwks", cache: 1h}}}
    second: {jwt: {issuer: "https://second.example.com", jwks: {uri: "http://idp.shop.svc/jwks"}, claims: [{name: role, values: [boss]}]}}
    key: {apiKey: {secrets: [{name: partners}], header: X-API-Key}}
    nokey: {apiKey: {secrets: [{name: missing}], header: X-API-Key}}
    staff: {basic: {secret: {name: staff}}}
    ask: {external: {service: {name: idp, port: 80}, path: /check, userHeader: X-User}}
    login: {oidc: {issuer: "https://id.example.com", authorizationEndpoint: "http://idp.shop.svc/authorize", tokenEndpoint: "http://idp.shop.svc/exchange", clientID: shop, clientSecret: {name: oidc}}}
  rateLimits:
    user: {stable: false, requests: 3, per: hour, by: user}
    tenant: {stable: false, requests: 2, per: hour, by: "header:X-Tenant"}
    address: {stable: false, requests: 2, per: hour, by: ip}
    total: {stable: false, requests: 2, per: hour}
    quota: {scope: shared, requests: 3, per: hour, by: user}
    daily: {requests: 4, per: day, by: user}
  defaults:
    parentRefs: [{name: public, namespace: gateways}]
    hostnames: [api.example.com]
    removal: {policy: immediate}
    maxRemovalPercent: 100
    settle: 6s
    auth: {enabled: true, schemes: {bearer: oauth}}
    cors: {origins: ["https://app.example.com"], headers: [authorization], credentials: true}
  services:
    - name: orders
      namespace: shop
      port: 80
      spec: {path: /openapi.json}
      rollout: {byVersion: false}
      rules: [{path: /admin/**, auth: oauth, scopes: [admin]}]
Y
cat > "$TMP/doc.py" <<'P'
import json, sys
jwt, key = [{"bearer": []}], [{"key": []}]
paths = {
  "/open": ([], None), "/jwt": (jwt, None), "/scoped": ([{"bearer": ["read"]}], None),
  "/either": ([{"bearer": ["read"]}, {"second": []}], None), "/key": (key, None), "/basic": ([{"staff": []}], None),
  "/ask": ([{"ask": []}], None), "/login": ([{"login": []}], None), "/both": ([{"bearer": [], "key": []}], None),
  "/items/{id}": ([], None), "/items/export": (jwt, None), "/admin/{x}": ([], None), "/lost": (None, None), "/nokey": ([{"nokey": []}], None),
  "/l/user": (key, "user"), "/l/jwt": (jwt, "user"), "/l/ask": ([{"ask": []}], "user"), "/l/tenant": ([], "tenant"), "/l/address": ([], "address"), "/l/total": ([], "total"),
  "/q/a": (key, "quota"), "/q/b": (key, "quota"), "/daily": (jwt, "daily"),
}
for change in sys.argv[1:]:
    p, how = change.split("=", 1)
    if how == "gone": del paths[p]
    else: paths[p] = (json.loads(how), paths.get(p, (None, None))[1])
out = {}
for p, (security, limit) in paths.items():
    o = {"x-autoroute-expose": True}
    if security is not None: o["security"] = security
    if limit: o["x-autoroute-rate-limit"] = limit
    out[p] = {"get": o}
print(json.dumps({"openapi": "3.0.0", "components": {}, "paths": out}))
P
doc() { python3 "$TMP/doc.py" "$@" | publish; }

step "first publication"
ALICE=$(token 'sub=alice&scope=read') EVE=$(token 'sub=eve&scope=other') ROOT=$(token 'sub=root&scope=read%20admin')
BOSS=$(curl -fs "http://$IP:$IDP/token?iss=https://second.example.com&sub=boss&role=boss") CLERK=$(curl -fs "http://$IP:$IDP/token?iss=https://second.example.com&sub=clerk&role=clerk")
doc
# From the first moment: never open.
leak() { local s; for p in jwt key basic ask login nokey admin/x items/export; do s=$(code "/$p"); case $s in 200) echo "/$p";; esac; done; }
( while [ ! -e "$TMP/stop" ]; do leak; done ) > "$TMP/leaks" & WATCH=$!; rm -f "$TMP/stop"
helm upgrade --install oa charts/openapi-autoroute -n autoroute --create-namespace \
  --set image.repository=${IMG%:*},image.tag=${IMG#*:} -f "$TMP/values.yaml" --wait --timeout 2m >/dev/null
T=$SECONDS; soon 90 200 /open; soon 60 200 /jwt -H "Authorization: Bearer $ALICE"; soon 60 200 /daily -H "Authorization: Bearer $ROOT"; echo "      $((SECONDS-T))s"
sleep 3; touch "$TMP/stop"; wait $WATCH; rm "$TMP/stop"
[ -s "$TMP/leaks" ] && bad "open for a moment: $(sort "$TMP/leaks" | uniq -c | tr '\n' ' ')" || ok "nothing was open before its policy"

step "who may call"
FORGED='-H X-Autoroute-User:mallory -H X-Autoroute-Client:mallory -H X-Autoroute-Login:mallory'
bearer() { printf 'Authorization: Bearer %s' "$1"; }
req 200 /open $FORGED; has x-seen-user ''
req 401 /jwt
req 401 /jwt -H 'Authorization: Bearer nonsense'
req 401 "/jwt?access_token=$ALICE"
req 200 /jwt -H "$(bearer "$ALICE")" $FORGED; has x-seen-user alice
req 401 /jwt -H "$(bearer "$BOSS")"
req 200 /scoped -H "$(bearer "$ALICE")"
req 403 /scoped -H "$(bearer "$EVE")"
req 200 /either -H "$(bearer "$ALICE")"
req 200 /either -H "$(bearer "$BOSS")"
req 403 /either -H "$(bearer "$EVE")"
req 403 /either -H "$(bearer "$CLERK")"
req 401 /key
req 401 /key -H 'X-API-Key: wrong'
req 200 /key -H 'X-API-Key: key-of-alice' $FORGED; has x-seen-user alice
req 401 /basic
req 200 /basic -u carol:secret $FORGED; has x-seen-user carol
req 403 /ask
req 200 /ask -H 'Authorization: pass dave' -H 'X-User: mallory' $FORGED; has x-seen-user dave
req 401 /both -H "$(bearer "$ALICE")"
req 401 /both -H 'X-API-Key: key-of-bob'
req 200 /both -H "$(bearer "$ALICE")" -H 'X-API-Key: key-of-bob'
req 200 /items/7
for p in /items/export /items/Export /items/%65xport /items/export.json '/items/export;v=1'; do
  got=$(ask "$p"); [ "$got" != 200 ] && ok "$got $p" || bad "$p is open"; done
req 200 /items/export -H "$(bearer "$ALICE")"
req 401 /admin/x
req 403 /admin/x -H "$(bearer "$ALICE")"
req 200 /admin/x -H "$(bearer "$ROOT")"
req 404 /lost
req 404 /nokey
log --tail=200 | grep -q 'GET /lost: the document does not say who' && ok "the reason is logged" || bad "no reason for /lost"

step "login"
req 302 /login; state=$(header location | sed -E 's/.*[?&]state=([^&]*).*/\1/')
jar() { tr -d '\r' < "$H" | sed -n 's/^set-cookie: \([^;]*\).*/\1/Ip' | paste -sd ';'; }
C=$(jar); grep -qi 'location: http://idp.shop.svc/authorize' "$H" && ok "sent to the provider" || bad "sent to $(header location)"
req 302 "/oauth2/orders/callback?code=x&state=$state" -H "Cookie: $C"; C2=$(jar)
req 200 /login -H "Cookie: $C2"
req 302 /login -H "Cookie: ${C2//[a-f]/0}"

step "browsers"
O='Origin: https://app.example.com'
req 200 /jwt -X OPTIONS -H "$O" -H 'Access-Control-Request-Method: GET'; has access-control-allow-origin https://app.example.com
req 401 /jwt -H "$O"; has access-control-allow-origin https://app.example.com
req 401 /jwt -H 'Origin: https://evil.example.com'; has access-control-allow-origin ''

step "how often"
many() { # STATUSES PATH [CURL ARGUMENTS]
  local want=$1 p=$2 got=; shift 2; for _ in $want; do got+="$(ask "$p" "$@") "; done
  [ "$got" = "$want " ] && ok "$p $(name "$@"): $want" || bad "$p $(name "$@"): $got, want $want"
}
many '401 401 401 401' /l/user
many '200 200 200 429' /l/user -H 'X-API-Key: key-of-alice'
many '200 200 200 429' /l/user -H 'X-API-Key: key-of-bob' -H "X-Autoroute-Client: $RANDOM"
many '200 200 200 429' /l/jwt -H "$(bearer "$ALICE")"
many '200 200 200 429' /l/ask -H 'Authorization: pass dave'
many '200 200 429' /l/tenant -H 'X-Tenant: one'
many '200 200 429' /l/tenant -H 'X-Tenant: two'
many '200 200 429' /l/tenant
many '200 200 429' /l/address
many '200 200 429' /l/total
many '200 200' /q/a -H 'X-API-Key: key-of-alice'
many '200 429' /q/b -H 'X-API-Key: key-of-alice'
many '200' /q/b -H 'X-API-Key: key-of-bob'

step "nothing to do means no writes"
v() { kubectl get httproute,securitypolicy,backendtrafficpolicy -n shop -l app.kubernetes.io/managed-by=openapi-autoroute -o json --show-managed-fields | python3 -c '
import json, sys
for i in json.load(sys.stdin)["items"]:
    print(i["metadata"]["name"], i["metadata"]["generation"], [m["time"] for m in i["metadata"]["managedFields"] if m["manager"] == "openapi-autoroute"])'; }
a=$(v); sleep 7; b=$(v); [ "$a" = "$b" ] && ok "untouched, $(count) policies" || bad "rewritten: $(diff <(echo "$a") <(echo "$b") | head -5)"

step "a daily counter survives changes of the routes"
many '200 200 200' /daily -H "$(bearer "$ALICE")"
doc '/daily=[{"bearer": ["read"]}]' '/extra=[]'
soon 30 200 /extra; soon 20 403 /daily -H "$(bearer "$EVE")"
many '200 429' /daily -H "$(bearer "$ALICE")"

step "documents that change their mind"
doc '/open=[{"bearer": []}]'
soon 15 401 /open
doc '/open=[]'; T=$SECONDS
sleep 2; req 401 /open
soon 30 200 /open; echo "      after $((SECONDS-T))s"

step "a secret that comes late"
req 404 /nokey
log --tail=300 | grep -q 'the gateway refused a route or a policy' && ok "the refusal is logged" || bad "no word about the missing secret"
kubectl -n shop create secret generic missing --from-literal=zoe=key-of-zoe >/dev/null
soon 40 200 /nokey -H 'X-API-Key: key-of-zoe'
kubectl -n shop delete secret missing >/dev/null; sleep 3
got=$(ask /nokey); [ "$got" != 200 ] && ok "$got without the secret" || bad "open without the secret"

step "a policy deleted by hand"
( while [ ! -e "$TMP/stop" ]; do code /jwt; echo; sleep 0.05; done ) > "$TMP/leaks" & WATCH=$!
kubectl -n shop delete securitypolicy -l app.kubernetes.io/managed-by=openapi-autoroute >/dev/null; sleep 6
touch "$TMP/stop"; wait $WATCH; rm "$TMP/stop"
echo "      answers meanwhile: $(sort "$TMP/leaks" | uniq -c | tr -s ' \n' ' ')"
req 401 /jwt; req 200 /jwt -H "$(bearer "$ALICE")"

step "no rate limits in the gateway"
helm upgrade eg oci://docker.io/envoyproxy/gateway-helm --version "$EG" -n envoy-gateway-system --reset-values --wait --timeout 5m >/dev/null
kubectl -n envoy-gateway-system rollout restart deploy/envoy-gateway >/dev/null; kubectl -n envoy-gateway-system rollout status deploy/envoy-gateway --timeout=2m >/dev/null
sleep 8; got=$(ask /l/total); [ "$got" != 200 ] && ok "$got /l/total" || bad "/l/total has no limit any more"
req 200 /jwt -H "$(bearer "$ALICE")"

step "only what is needed stays"
python3 -c 'print("{\"openapi\":\"3.0.0\",\"paths\":{\"/open\":{\"get\":{\"x-autoroute-expose\":true,\"security\":[]}}}}")' | publish
soon 20 404 /jwt; end=$((SECONDS+40)); until [ "$(count)" = 1 ] || [ $SECONDS -ge $end ]; do sleep 1; done
[ "$(count)" = 1 ] && ok "one policy left, for cors" || bad "$(count) policies left"
req 200 /open

echo; [ $fails = 0 ] && echo "all passed" || { echo "$fails failed"; log --tail=15 | cut -c1-600; exit 1; }
