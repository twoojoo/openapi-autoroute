package config

import (
	"strings"
	"testing"
	"time"
)

const good = `
defaults:
  parentRefs: [{name: gw}]
  hostnames: [api.example.com]
  paramPatterns: {"*Id": uuid}
services:
  - name: orders
    namespace: shop
    port: 80
    spec: {path: /openapi.json}
  - name: catalog
    namespace: shop
    service: catalog-v2
    port: 8080
    spec: {url: "https://example.com/openapi.yaml"}
    hostnames: ["*.example.org"]
    expose: all
    removal: {policy: manual}
    maxRemovalPercent: 0
    preflight: false
    paramPatterns: {slug: any}
    exclude: ["/internal/**", "/a/*/b", "/o/{id}"]
    extraPaths: [{value: /socket.io}, {value: /export, timeouts: {request: 0s}}]
    timeouts: {request: 90500ms}
    denyPrefixes: [/api]
    strict: true
    settle: 1m
`

func TestDefaultsAndOverrides(t *testing.T) {
	c, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if c.Interval.Std() != 30*time.Second || c.Mode != ModeEnforce || !*c.ConflictCheck {
		t.Errorf("top level defaults: %+v", c)
	}
	o, g := c.Services[0], c.Services[1]
	if o.Expose != ExposeMarked || o.Removal.Policy != RemovalDrain || !*o.Rollout.ByVersion || *o.Rollout.ReadinessGate || o.Removal.After.Std() != 5*time.Minute ||
		*o.MaxRemovalPercent != 50 || !*o.Preflight || o.SpecURL() != "http://orders.shop.svc:80/openapi.json" {
		t.Errorf("orders: %+v", o)
	}
	if g.Expose != ExposeAll || g.Removal.Policy != RemovalManual || *g.MaxRemovalPercent != 0 || *g.Preflight ||
		g.Hostnames[0] != "*.example.org" || g.ParamPatterns["*Id"] != "uuid" || g.ParamPatterns["slug"] != "any" ||
		g.ExtraPaths[0].Type != "PathPrefix" || g.SpecURL() != "https://example.com/openapi.yaml" {
		t.Errorf("catalog: %+v", g)
	}
	if *o.Strict || o.Settle.Std() != 5*time.Minute || !*g.Strict || g.Settle.Std() != time.Minute || g.DenyPrefixes[0] != "/api" {
		t.Errorf("strict, settle, denyPrefixes: %+v %+v", o, g)
	}
	if o.Timeouts.Request != nil || *g.Timeouts.Request != "90s500ms" || *g.ExtraPaths[0].Timeouts.Request != "90s500ms" || *g.ExtraPaths[1].Timeouts.Request != "0s" {
		t.Errorf("timeouts: %+v %+v", o.Timeouts, g)
	}
	if _, leaked := o.ParamPatterns["slug"]; leaked {
		t.Error("a service setting leaked into another")
	}
}

func TestRefuses(t *testing.T) {
	for _, tt := range []struct{ from, to, want string }{
		{"expose: all", "exposes: all", "exposes"},
		{"expose: all", "expose: everything", "not valid"},
		{"policy: manual", "policy: never", "not valid"},
		{"port: 8080", "port: 0", "port"},
		{"name: catalog", "name: orders", "duplicate"},
		{"hostnames: [api.example.com]", "", "hostnames is required"},
		{"parentRefs: [{name: gw}]", "", "parentRefs is required"},
		{`spec: {path: /openapi.json}`, `spec: {path: /a, url: "http://b"}`, "exactly one"},
		{`spec: {path: /openapi.json}`, `spec: {url: "file:///etc/passwd"}`, "http or https"},
		{"/a/*/b", "/a/**/b", "only at the end"},
		{"/a/*/b", "/a/x*", "whole path segment"},
		{"slug: any", "slug: regex", "not valid"},
		{"request: 0s", "request: -1s", "between 0s and 24h"},
		{"request: 0s", "request: 30", "not a duration"},
		{"value: /socket.io", "value: socket", "not a valid path"},
		{"denyPrefixes: [/api]", "denyPrefixes: [api]", "not a valid path"},
		{"denyPrefixes: [/api]", "denyPrefixes: [/socket.io/]", "also in the extraPaths of service catalog"},
		{"strict: true", "rollout: {readinessGate: true}", "needs rollout.byVersion and spec.path"},
		{"defaults:", "interval: 10\ndefaults:", "not a duration"},
		{"defaults:", "interval: 10ms\ndefaults:", "at least 1s"},
	} {
		if !strings.Contains(good, tt.from) {
			t.Fatalf("bad test: %q", tt.from)
		}
		_, err := Parse([]byte(strings.Replace(good, tt.from, tt.to, 1)))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error %v, want %q", tt.to, err, tt.want)
		}
	}
	for _, doc := range []string{"", good + "\n---\nmode: observe\n"} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Error("accepted")
		}
	}
}

const policies = `
auth:
  oauth: {jwt: {issuer: "https://id", jwks: {uri: "https://id/jwks", cache: 1h}}}
  key: {apiKey: {secrets: [{name: keys}]}}
  ask: {external: {service: {name: authz, port: 80}}}
  login: {oidc: {issuer: "https://id", clientID: me, clientSecret: {name: s}}}
  staff: {basic: {secret: {name: staff}}}
rateLimits:
  short: {requests: 100, per: minute, by: user}
  long: {scope: shared, limits: [{requests: 2, per: second, by: [ip]}, {requests: 9, per: day}]}
defaults:
  parentRefs: [{name: gw}]
  hostnames: [api.example.com]
  auth: {enabled: true, schemes: {bearer: oauth}}
  rateLimit: short
  cors: {origins: ["https://app.example.com"], credentials: true}
services:
  - name: a
    namespace: shop
    port: 80
    spec: {path: /o}
    rules: [{path: /admin/**, auth: oauth, scopes: [admin], rateLimit: long}]
    extraPaths: [{value: /ws, auth: none}]
  - {name: b, namespace: shop, port: 80, spec: {path: /o}, auth: {enabled: false}, rateLimit: none}
`

func TestPolicies(t *testing.T) {
	c, err := Parse([]byte(policies))
	if err != nil {
		t.Fatal(err)
	}
	a, b := c.Services[0], c.Services[1]
	if !*a.Auth.Enabled || a.Auth.Schemes["bearer"] != "oauth" || a.RateLimit != "short" || a.CORS == nil || !a.Policies() {
		t.Errorf("a: %+v", a)
	}
	if *b.Auth.Enabled || b.RateLimit != "none" {
		t.Errorf("b: %+v", b)
	}
	if c.Auth["oauth"].JWT.UserClaim != "sub" || c.Auth["key"].APIKey.Header != "X-API-Key" || c.Auth["ask"].External.Protocol != "http" {
		t.Errorf("providers: %+v", c.Auth)
	}
	short, long := c.RateLimits["short"], c.RateLimits["long"]
	if *short.Stable || !*long.Stable || short.Scope != ScopeEndpoint || len(short.Limits) != 1 || short.Limits[0].By[0] != ByUser {
		t.Errorf("limits: %+v %+v", short, long)
	}
	plain, err := Parse([]byte(good))
	if err != nil || plain.Services[0].Policies() {
		t.Errorf("policies nobody asked for: %v", err)
	}
	for _, tt := range []struct{ from, to, want string }{
		{"auth: oauth, scopes", "auth: nope, scopes", "no auth provider"},
		{"auth: oauth, scopes", "auth: key, scopes", "only a jwt"},
		{"auth: oauth, scopes", "auth: none, scopes", "no auth provider"},
		{"rateLimit: long", "rateLimit: nope", "no rate limit"},
		{"rateLimit: short", "rateLimit: nope", "no rate limit"},
		{"/ws, auth: none", "/ws", "say who may call it"},
		{"bearer: oauth", "bearer: nope", "no auth provider"},
		{"per: minute", "per: week", "per must be"},
		{"by: user", "by: name", "by \"name\""},
		{"requests: 100", "requests: 0", "at least 1"},
		{"scope: shared", "scope: all", "scope must be"},
		{`issuer: "https://id", jwks`, `jwks`, "issuer is required"},
		{"cache: 1h", "configMap: x", "exactly one of jwks"},
		{"basic: {secret: {name: staff}}", "", "exactly one of jwt"},
		{"port: 80}}}", "port: 80}, protocol: grpc, path: /x}}", "only for http"},
		{`["https://app.example.com"]`, `["*"]`, "not allowed for every origin"},
		{"clientID: me", "clientID: me, tokenEndpoint: https://id/t", "go together"},
		{"login:", "none:", "not a valid name"},
		{"enabled: false}", "enabled: false}, rules: [{path: /x, auth: oauth}]", "needs auth.enabled"},
	} {
		if !strings.Contains(policies, tt.from) {
			t.Fatalf("bad test: %q", tt.from)
		}
		_, err := Parse([]byte(strings.Replace(policies, tt.from, tt.to, 1)))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error %v, want %q", tt.to, err, tt.want)
		}
	}
}
