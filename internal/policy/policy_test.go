package policy

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

const providers = `
auth:
  oauth: {jwt: {issuer: "https://id", jwks: {uri: "https://id/jwks"}}}
  other: {jwt: {issuer: "https://other", jwks: {uri: "https://other/jwks"}}}
  key: {apiKey: {secrets: [{name: keys}]}}
  ask: {external: {service: {name: authz, port: 80}}}
  login: {oidc: {issuer: "https://id", clientID: me, clientSecret: {name: s}}}
  staff: {basic: {secret: {name: staff}}}
rateLimits:
  user: {requests: 100, per: minute, by: user}
  total: {requests: 5, per: second}
  daily: {requests: 9, per: day, by: [user, "header:X-Tenant"]}
  quota: {scope: shared, requests: 9, per: day, by: ip}
defaults:
  parentRefs: [{name: gw}]
  hostnames: [api.example.com]
  auth: {enabled: true, schemes: {bearer: oauth}}
services:
  - {name: a, namespace: shop, port: 80, spec: {path: /o}, %s}
`

func resolver(t *testing.T, service string) *Resolver {
	t.Helper()
	c, err := config.Parse([]byte(fmt.Sprintf(providers, service)))
	if err != nil {
		t.Fatal(err)
	}
	return New(c, c.Services[0])
}

// operation reads an operation through the real parser.
func operation(t *testing.T, path, fields string) spec.Operation {
	t.Helper()
	d, err := spec.Parse([]byte(`{"openapi":"3.0.0","paths":{"` + path + `":{"get":{` + fields + `}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	// The state keeps it as JSON.
	var back spec.Access
	b, _ := json.Marshal(d.Operations[0].Access)
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, *d.Operations[0].Access) {
		t.Fatalf("%s does not survive the state: %+v %+v", b, back, d.Operations[0].Access)
	}
	return d.Operations[0]
}

func TestResolve(t *testing.T) {
	const off = "auth: {enabled: false}"
	for _, tt := range []struct{ name, service, path, op, want string }{
		{"undeclared", "", "/x", ``, "! does not say who"},
		{"open", "", "/x", `"security":[]`, ""},
		{"open, the other way", "", "/x", `"security":[{}]`, ""},
		{"open by extension", "", "/x", `"security":[{"oauth":[]}],"x-autoroute-auth":"none"`, ""},
		{"jwt", "", "/x", `"security":[{"oauth":["b","a"]}]`, "jwt oauth(a b)"},
		{"mapped name", "", "/x", `"security":[{"bearer":[]}]`, "jwt oauth"},
		{"mapping is for schemes only", "", "/x", `"x-autoroute-auth":"bearer"`, "! no auth provider"},
		{"extension wins", "", "/x", `"security":[{"oauth":[]}],"x-autoroute-auth":{"use":"key"}`, "api key"},
		{"both", "", "/x", `"security":[{"oauth":["a"],"key":[]}]`, "jwt oauth(a) + api key"},
		{"either jwt", "", "/x", `"security":[{"oauth":["a"]},{"other":[]}]`, "jwt oauth(a) or jwt other"},
		{"either of two kinds", "", "/x", `"security":[{"oauth":[]},{"key":[]}]`, "! only jwt"},
		{"either jwt or jwt with key", "", "/x", `"security":[{"oauth":[]},{"other":[],"key":[]}]`, "! only jwt"},
		{"optional", "", "/x", `"security":[{"oauth":[]},{}]`, "! optional"},
		{"same twice", "", "/x", `"security":[{"oauth":["a"]},{"oauth":["b"]}]`, "! alternative to itself"},
		{"unknown", "", "/x", `"security":[{"nope":[]}]`, "! no auth provider"},
		{"scopes without jwt", "", "/x", `"security":[{"key":["a"]}]`, "! cannot check scopes"},
		{"two on one header", "", "/x", `"security":[{"oauth":[],"staff":[]}]`, "! Authorization"},
		{"oidc alone", "", "/x", `"security":[{"login":[],"key":[]}]`, "! oidc cannot be combined"},
		{"two jwt together", "", "/x", `"security":[{"oauth":[],"other":[]}]`, "! same kind"},
		{"malformed", "", "/x", `"security":"oauth"`, "! must be a list"},
		{"malformed extension", "", "/x", `"x-autoroute-auth":{"use":"oauth","scope":["a"]}`, "! unknown field"},

		{"rule on an open path", "rules: [{path: /admin/**, auth: oauth, scopes: [admin]}]", "/admin/x", `"security":[]`, "jwt oauth(admin)"},
		{"rule on an undeclared path", "rules: [{path: /admin/**, auth: oauth}]", "/admin/x", ``, "jwt oauth"},
		{"rule adds scopes", "rules: [{path: /admin/**, auth: oauth, scopes: [admin]}]", "/admin/x", `"security":[{"oauth":["r"]}]`, "jwt oauth(admin r)"},
		{"rule leaves one alternative", "rules: [{path: /admin/**, auth: oauth}]", "/admin/x", `"security":[{"oauth":["r"]},{"other":[]}]`, "jwt oauth(r)"},
		{"rule adds a kind", "rules: [{path: /admin/**, auth: key}]", "/admin/x", `"security":[{"oauth":[]}]`, "jwt oauth + api key"},
		{"rule against the document", "rules: [{path: /admin/**, auth: oauth}]", "/admin/x", `"security":[{"other":[]}]`, "! same kind"},
		{"rule elsewhere", "rules: [{path: /admin/**, auth: oauth}]", "/x", `"security":[]`, ""},
		{"rule for another method", "rules: [{path: /admin/**, methods: [POST], auth: oauth}]", "/admin/x", `"security":[]`, ""},

		{"off", off, "/x", `"security":[{"nope":[]}]`, ""},
		{"off, with the extension", off, "/x", `"x-autoroute-auth":"oauth"`, "! auth.enabled is off"},
		{"off, open by extension", off, "/x", `"x-autoroute-auth":"none"`, ""},

		{"limit", "", "/x", `"security":[{"key":[]}],"x-autoroute-rate-limit":"user"`, "api key | user 100/minute by user"},
		{"limit by nobody", "", "/x", `"security":[],"x-autoroute-rate-limit":"user"`, "! counts by user"},
		{"default limit", "rateLimit: user", "/x", `"security":[{"oauth":[]}]`, "jwt oauth | user 100/minute by user"},
		{"default limit on an open path", "rateLimit: user", "/x", `"security":[]`, " | user 100/minute by ip"},
		{"no limit", "rateLimit: user", "/x", `"security":[],"x-autoroute-rate-limit":"none"`, ""},
		{"unknown limit", "", "/x", `"security":[],"x-autoroute-rate-limit":"nope"`, "! no rate limit"},
		{"malformed limit", off, "/x", `"x-autoroute-rate-limit":3`, "! must name a profile"},
		{"stable", "", "/x/{id}", `"security":[{"key":[]}],"x-autoroute-rate-limit":"daily"`, "api key | daily 9/day by user+header:X-Tenant @GET /x/{}"},
		{"shared", "", "/x", `"security":[],"x-autoroute-rate-limit":"quota"`, " | quota 9/day by ip shared"},
		{"rule on a limit", "rules: [{path: /x, rateLimit: total}]", "/x", `"security":[],"x-autoroute-rate-limit":"none"`, " | total 5/second"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := resolver(t, tt.service).Resolve(operation(t, tt.path, tt.op))
			got := DecodeAuth(p.Auth).Names()
			if p.Limit != "" {
				l := DecodeLimit(p.Limit)
				got += " | " + l.String()
				if p.Counter != "" {
					got += " @" + p.Counter
				}
			}
			if err != nil {
				got = "! " + err.Error()
			}
			if want, isErr := strings.CutPrefix(tt.want, "! "); isErr && (err == nil || !strings.Contains(got, want)) || !isErr && got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTighter(t *testing.T) {
	r := resolver(t, "")
	auth := func(security string) string {
		p, err := r.Resolve(operation(t, "/x", `"security":`+security))
		if err != nil {
			t.Fatal(err)
		}
		return p.Auth
	}
	open, jwt, read, both, key, any := auth(`[]`), auth(`[{"oauth":[]}]`), auth(`[{"oauth":["r"]}]`),
		auth(`[{"oauth":[],"key":[]}]`), auth(`[{"key":[]}]`), auth(`[{"oauth":[]},{"other":[]}]`)
	for _, tt := range []struct {
		a, b           string
		aTight, bTight bool
	}{
		{open, open, true, true},
		{jwt, open, true, false},
		{read, jwt, true, false},
		{both, jwt, true, false},
		{both, key, true, false},
		{jwt, any, true, false},
		{read, any, true, false},
		{key, jwt, false, false},
		{both, read, false, false},
	} {
		if Tighter(tt.a, tt.b) != tt.aTight || Tighter(tt.b, tt.a) != tt.bTight {
			t.Errorf("%s and %s", tt.a, tt.b)
		}
	}
}

func TestExtra(t *testing.T) {
	r := resolver(t, "extraPaths: [{value: /ws, auth: oauth, scopes: [x]}, {value: /open, auth: none, rateLimit: total}]")
	a, err1 := r.Extra(r.svc.ExtraPaths[0])
	b, err2 := r.Extra(r.svc.ExtraPaths[1])
	if err1 != nil || err2 != nil || DecodeAuth(a.Auth).Names() != "jwt oauth(x)" || b.Auth != "" || DecodeLimit(b.Limit).Profile != "total" {
		t.Errorf("%+v %v, %+v %v", a, err1, b, err2)
	}
	if (b == expose.Policy{}) {
		t.Error("no limit")
	}
}
