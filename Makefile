VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')

.PHONY: build test fuzz chart e2e policies scale rollout image docs docs-build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o openapi-autoroute ./cmd/openapi-autoroute

test:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo 'run gofmt -w .'; exit 1; }
	go vet ./...
	go test -race -short ./...
	go test ./internal/expose ./internal/rollout ./internal/engine

fuzz:
	go test -run xxx -fuzz FuzzNotWords -fuzztime 30s ./internal/expose
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/spec

chart:
	helm lint charts/openapi-autoroute -f test/e2e/values.yaml
	helm template oa charts/openapi-autoroute -f test/e2e/values.yaml --set replicas=2,podMonitor.enabled=true >/dev/null

# Needs Docker, kubectl, helm and curl. KEEP=1 leaves the cluster running.
e2e:
	test/e2e/run.sh

# Add SPEC=openapi.json to try your own document.
scale:
	test/e2e/scale.sh

image:
	docker build --build-arg VERSION=$(VERSION) -t openapi-autoroute:$(VERSION) .

# Authentication and rate limits. EG=v1.10.1 for another Envoy Gateway.
policies:
	test/e2e/policies.sh

# The documentation, with live reload. Needs Node.js 20 or later.
docs: docs/node_modules
	cd docs && npm run dev

docs-build: docs/node_modules
	cd docs && npm run build

docs/node_modules: docs/package-lock.json
	cd docs && npm ci && touch node_modules

# Releases under traffic.
rollout:
	test/e2e/rollout.sh
