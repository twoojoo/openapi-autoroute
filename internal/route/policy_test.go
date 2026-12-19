package route

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

const policies = `
auth:
  oauth: {jwt: {issuer: "https://id", audiences: [api], jwks: {uri: "https://id/jwks", cache: 1h}}}
  other: {jwt: {issuer: "https://other", jwks: {configMap: keys}, header: X-Token, claims: [{name: role, values: [a], array: true}]}}
  key: {apiKey: {secrets: [{name: keys}]}}
  ask: {external: {service: {name: authz, port: 80}, path: /check, userHeader: X-User, timeout: 1500ms}}
  login: {oidc: {issuer: "https://id", clientID: me, clientSecret: {name: s}}}
  staff: {basic: {secret: {name: staff}}}
rateLimits:
  user: {requests: 100, per: minute, by: user}
  mixed: {scope: shared, limits: [{requests: 5, per: day, by: [ip, "header:X-Tenant"]}, {requests: 9, per: second}]}
services:
  - {name: a, namespace: shop, port: 80, spec: {path: /o}, hostnames: [h], parentRefs: [{name: gw}], auth: {enabled: true},
     cors: {origins: ["https://app"], maxAge: 1m}}
`

func policySpecs(t *testing.T, security, limit string) (expose.Policy, map[string]string) {
	t.Helper()
	c, err := config.Parse([]byte(policies))
	if err != nil {
		t.Fatal(err)
	}
	d, err := spec.Parse([]byte(`{"openapi":"3.0.0","paths":{"/x":{"get":{"security":` + security + `,"x-autoroute-rate-limit":"` + limit + `"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := policy.New(c, c.Services[0]).Resolve(d.Operations[0])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, o := range Policies(c.Services[0], "one", p) {
		if !o.Same(o) {
			t.Error("not the same as itself")
		}
		b, _ := json.Marshal(o.Spec)
		out[o.Kind] = string(b)
	}
	return p, out
}

func TestSecurityPolicies(t *testing.T) {
	const cors = `"cors":{"allowCredentials":false,"allowMethods":["GET","HEAD","POST","PUT","PATCH","DELETE"],"allowOrigins":["https://app"],"maxAge":"60s"}`
	for _, tt := range []struct {
		security string
		want     []string
		not      string
	}{
		{`[]`, nil, "jwt"},
		{`[{"oauth":[]}]`, []string{
			`"jwt":{"optional":false,"providers":[{"audiences":["api"],"claimToHeaders":[{"claim":"sub","header":"X-Autoroute-User"}],"extractFrom":{"headers":[{"name":"Authorization","valuePrefix":"Bearer "}]},"issuer":"https://id","name":"oauth","remoteJWKS":{"cacheDuration":"3600s","uri":"https://id/jwks"}}]}`,
		}, "authorization"},
		{`[{"oauth":["r"]},{"other":[]}]`, []string{
			`"authorization":{"defaultAction":"Deny","rules":[{"action":"Allow","name":"oauth","principal":{"jwt":{"provider":"oauth","scopes":["r"]}}},{"action":"Allow","name":"other","principal":{"jwt":{"claims":[{"name":"role","valueType":"StringArray","values":["a"]}],"provider":"other"}}}]}`,
			`"localJWKS":{"type":"ValueRef","valueRef":{"group":"","kind":"ConfigMap","name":"keys"}}`,
			`"extractFrom":{"headers":[{"name":"X-Token"}]}`,
		}, "iss\""},
		{`[{"key":[]}]`, []string{`"apiKeyAuth":{"credentialRefs":[{"group":"","kind":"Secret","name":"keys"}],"extractFrom":[{"headers":["X-API-Key"]}],"forwardClientIDHeader":"X-Autoroute-Client","sanitize":true}`}, "jwt"},
		{`[{"ask":[]}]`, []string{`"extAuth":{"failOpen":false,"http":{"backendRefs":[{"group":"","kind":"Service","name":"authz","port":80}],"headersToBackend":["X-User"],"path":"/check"},"timeout":"1500ms"}`}, "jwt"},
		{`[{"staff":[]}]`, []string{`"basicAuth":{"forwardUsernameHeader":"X-Autoroute-Login","users":{"group":"","kind":"Secret","name":"staff"}}`}, "jwt"},
		{`[{"login":[]}]`, []string{`"redirectURL":"%REQ(x-forwarded-proto)%://%REQ(:authority)%/oauth2/a/callback"`, `"logoutPath":"/oauth2/a/logout"`}, "jwt"},
	} {
		_, got := policySpecs(t, tt.security, "none")
		for _, w := range append(tt.want, cors, `"matchLabels":{`) {
			if !strings.Contains(got[SecurityKind], w) {
				t.Errorf("%s lacks %s:\n%s", tt.security, w, got[SecurityKind])
			}
		}
		if strings.Contains(got[SecurityKind], `"`+tt.not) {
			t.Errorf("%s has %s:\n%s", tt.security, tt.not, got[SecurityKind])
		}
	}
}

func TestTrafficPolicies(t *testing.T) {
	p, got := policySpecs(t, `[{"key":[]}]`, "user")
	if want := `"rules":[{"clientSelectors":[{"headers":[{"name":"X-Autoroute-Client","type":"Distinct"}]}],"limit":{"requests":100,"unit":"Minute"},"shared":false},` +
		`{"clientSelectors":[{"headers":[{"invert":true,"name":"X-Autoroute-Client","type":"RegularExpression","value":".+"}]}],"limit":{"requests":100,"unit":"Minute"},"shared":false}]`; !strings.Contains(got[TrafficKind], want) {
		t.Errorf("%s", got[TrafficKind])
	}
	q, got := policySpecs(t, `[]`, "mixed")
	for _, w := range []string{`"value":"0.0.0.0/0"`, `"value":"::/0"`, `"shared":true`, `"mergeType":"StrategicMerge"`, `{"limit":{"requests":9,"unit":"Second"},"shared":true}`} {
		if !strings.Contains(got[TrafficKind], w) {
			t.Errorf("no %s in %s", w, got[TrafficKind])
		}
	}
	if n := strings.Count(got[TrafficKind], `"limit":`); n != 5 {
		t.Errorf("%d rules, want 5", n)
	}

	// A shared policy keeps its name, and its counters, when its content changes.
	r := q
	r.Limit = strings.Replace(q.Limit, "9", "10", 1)
	if q.Limit == r.Limit || limitID(q) != limitID(r) {
		t.Error("a shared limit was renamed")
	}
	// A lasting counter is named after the route: whatever changes, it stays.
	r = p
	r.Counter = "GET /x"
	s := r
	s.Auth, s.Limit = "", strings.Replace(p.Limit, "100", "101", 1)
	if a, b := GroupOf(nil, r), GroupOf(nil, s); a.base("a") != b.base("a") || a.Policy() == b.Policy() {
		t.Error("a lasting counter starts again")
	}
	r = p
	r.Limit = strings.Replace(p.Limit, "100", "101", 1)
	if limitID(p) == limitID(r) {
		t.Error("a limit changes under the routes that use it")
	}
}

func TestSameNoticesWhatMatters(t *testing.T) {
	o := Object{Labels: map[string]string{"a": "b"}, Spec: plain(object{"list": []int{1, 2}, "in": object{"x": true}})}
	edit := func(labels map[string]string, spec object) bool {
		return o.Same(Object{Labels: labels, Spec: plain(spec)})
	}
	if !edit(map[string]string{"a": "b", "c": "d"}, object{"list": []int{1, 2}, "in": object{"x": true, "filled": 1}, "more": 1}) {
		t.Error("what the cluster fills in is a difference")
	}
	for _, s := range []object{{"list": []int{1, 2, 3}, "in": object{"x": true}}, {"list": []int{1, 2}, "in": object{"x": false}}, {"list": []int{1, 2}}} {
		if edit(map[string]string{"a": "b"}, s) {
			t.Errorf("%v passes", s)
		}
	}
	if edit(nil, object{"list": []int{1, 2}, "in": object{"x": true}}) {
		t.Error("a lost label goes unnoticed")
	}
}
