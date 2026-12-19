# Creates the cluster; sourced by run.sh and scale.sh from the project root.
# shellcheck shell=bash
K3S=${K3S:-rancher/k3s:v1.34.1-k3s1}
EG=${EG:-v1.7.0}
NODE=${NODE:-openapi-autoroute-e2e}
EG_ARGS=()
if [ -n "${LIMITS:-}" ]; then # rate limits need Redis
  REDIS=redis:7-alpine IMAGES=redis:7-alpine
  docker image inspect $REDIS >/dev/null 2>&1 || docker pull -q $REDIS >/dev/null
  # By default the timeout is 20ms, after which a request is not counted.
  EG_ARGS=(--set config.envoyGateway.rateLimit.backend.type=Redis --set config.envoyGateway.rateLimit.timeout=1s
    --set config.envoyGateway.rateLimit.backend.redis.url=redis.shop.svc:6379)
fi
DEV=$PWD/.dev; mkdir -p "$DEV"
export KUBECONFIG=$DEV/$NODE.kubeconfig
IMG=openapi-autoroute:e2e APP=openapi-autoroute-app:e2e

cleanup() { [ -n "${KEEP:-}" ] || docker rm -fv $NODE >/dev/null 2>&1 || true; }
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }
fails=0
ok()   { printf 'ok    %s\n' "$1"; }
bad()  { printf 'FAIL  %s\n' "$1"; fails=$((fails+1)); }

step "images"
build() { # name, package
  local d; d=$(mktemp -d)
  CGO_ENABLED=0 go build -trimpath -o "$d/app" "$2"
  printf 'FROM scratch\nCOPY app /app\nUSER 65532:65532\nENTRYPOINT ["/app"]\n' | docker build -q -t "$1" -f - "$d" >/dev/null
  rm -rf "$d"
}
[ -n "${BUILT:-}" ] || { build $IMG ./cmd/openapi-autoroute & build $APP ./test/e2e/app & wait; }

step "cluster"
if ! docker inspect $NODE >/dev/null 2>&1; then
  # No search domain from the host: some answer for every name there is, and
  # Envoy would take that for the address of its rate limit service.
  docker run -d --name $NODE --privileged --dns-search . --tmpfs /run --tmpfs /var/run "$K3S" server \
    --disable=traefik,servicelb,metrics-server --tls-san=0.0.0.0 >/dev/null
fi
IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $NODE)
until docker exec $NODE test -s /etc/rancher/k3s/k3s.yaml; do sleep 1; done
(umask 077; docker exec $NODE cat /etc/rancher/k3s/k3s.yaml | sed "s/127.0.0.1/$IP/" > "$KUBECONFIG")
until kubectl get nodes 2>/dev/null | grep -q ' Ready'; do sleep 1; done
# shellcheck disable=SC2086
docker save $IMG $APP ${IMAGES:-} | docker exec -i $NODE ctr -n k8s.io images import - >/dev/null

step "envoy gateway $EG"
helm upgrade --install eg oci://docker.io/envoyproxy/gateway-helm --version "$EG" \
  -n envoy-gateway-system --create-namespace "${EG_ARGS[@]}" --wait --timeout 5m >/dev/null
kubectl apply -f test/e2e/manifests.yaml >/dev/null
kubectl -n shop rollout status deploy/orders deploy/catalog --timeout=2m >/dev/null
kubectl -n gateways wait gateway/public --for=condition=Accepted --timeout=2m >/dev/null
GWSVC="-n envoy-gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=public"
until PORT=$(kubectl $GWSVC -o jsonpath='{.items[0].spec.ports[0].nodePort}' 2>/dev/null) && [ -n "$PORT" ]; do sleep 1; done
ORDERS=$(kubectl -n shop get svc orders -o jsonpath='{.spec.ports[0].nodePort}')

# code PATH [METHOD] [HOST]: the status as seen by a client
code() { curl -s -o /dev/null -m 8 --path-as-is -X "${2:-GET}" -H "Host: ${3:-api.example.com}" -w '%{http_code}' "http://$IP:$PORT$1" || true; }
expect() { # STATUS PATH [METHOD] [HOST]
  local got; got=$(code "$2" "${3:-GET}" "${4:-api.example.com}")
  if [ "$got" = "$1" ]; then ok "$1 ${3:-GET} $2"; else bad "${3:-GET} $2: got $got, want $1"; fi
}
within() { # SECONDS STATUS PATH: the status appears in time
  local end=$((SECONDS+$1)) got
  while got=$(code "$3"); [ "$got" != "$2" ]; do
    if [ $SECONDS -ge $end ]; then bad "GET $3: still $got after $1s, want $2"; return; fi; sleep 0.5
  done; ok "$2 GET $3 within $1s"
}
publish() { curl -fs --retry 20 --retry-delay 1 --retry-connrefused -X PUT --data-binary @- "http://$IP:$ORDERS/openapi.json"; }
install() { helm upgrade --install oa charts/openapi-autoroute -n autoroute --create-namespace \
  --set image.repository=${IMG%:*},image.tag=${IMG#*:},podAnnotations.t="t$RANDOM" -f test/e2e/values.yaml "$@" --wait --timeout 2m >/dev/null; }
log() { kubectl -n autoroute logs deploy/oa-openapi-autoroute "$@"; }
cli() { go run ./cmd/openapi-autoroute "$@"; }
backing() { # an identity provider, and Redis with LIMITS. Sets IDP, its port
  { [ -z "${LIMITS:-}" ] || cat <<Y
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
Y
    cat <<Y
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
Y
  } | kubectl apply -f - >/dev/null
  kubectl -n shop rollout status deploy/idp --timeout=2m >/dev/null
  if [ -n "${LIMITS:-}" ]; then
    kubectl -n shop rollout status deploy/redis --timeout=2m >/dev/null
    kubectl -n envoy-gateway-system rollout status deploy/envoy-ratelimit --timeout=3m >/dev/null
  fi
  IDP=$(kubectl -n shop get svc idp -o jsonpath='{.spec.ports[0].nodePort}')
}
token() { curl -fs --retry 20 --retry-connrefused --retry-delay 1 "http://$IP:$IDP/token?iss=https://id.example.com&aud=shop&$1"; }
