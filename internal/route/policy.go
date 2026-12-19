package route

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/json"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
)

const (
	// AuthLabel and LimitLabel are what the policies select routes by.
	AuthLabel  = "autoroute.twoojoo.github.io/auth"
	LimitLabel = "autoroute.twoojoo.github.io/limit"

	PolicyVersion = FilterGroup + "/v1alpha1"
	SecurityKind  = "SecurityPolicy"
	TrafficKind   = "BackendTrafficPolicy"
)

// Group is what the endpoints of a route have in common.
type Group struct {
	// Versions is empty for the service itself.
	Versions []string
	// AuthID and LimitID name the policies, empty for none.
	AuthID, LimitID string
	// Auth is what callers need, as in expose.Policy.
	Auth string
	// Counter is set for the route of one endpoint whose counters must last.
	// Envoy Gateway names them after the route, so its name never changes and
	// its policies do, in place. A shared policy for each endpoint would do
	// too, but every one of those slows down every request.
	Counter string
}

func GroupOf(versions []string, p expose.Policy) Group {
	g := ParkOf(p)
	g.Versions = versions
	if len(versions) == 0 && p.Counter != "" {
		g.Counter = policy.Hash(p.Counter)
	}
	return g
}

// ParkOf is the group of the route that shows policies to the gateway.
func ParkOf(p expose.Policy) Group {
	return Group{AuthID: authID(p), LimitID: limitID(p), Auth: p.Auth}
}

// LiveGroup is the group a route was built for.
func LiveGroup(r gwv1.HTTPRoute) Group {
	c := read(r)
	return Group{Versions: c.Versions, AuthID: c.AuthID, LimitID: c.LimitID, Auth: c.Auth, Counter: c.Counter}
}

// Policy identifies the policies of the group, empty for none.
func (g Group) Policy() string {
	if g.AuthID+g.LimitID == "" {
		return ""
	}
	return g.AuthID + "/" + g.LimitID
}

// Key identifies the group within its service.
func (g Group) Key() string {
	if g.Counter != "" {
		return "#" + g.Counter
	}
	k := strings.Join(g.Versions, "+")
	if p := g.Policy(); p != "" {
		k += "|" + p
	}
	return k
}

func (g Group) base(service string) string {
	n := baseName(service, g.Versions)
	if g.Counter != "" {
		return n + "-c" + g.Counter
	}
	if p := g.Policy(); p != "" {
		n += "-p" + hash(p)
	}
	return n
}

func (g Group) labels(instance, service string) map[string]string {
	l := Labels(instance, service)
	if g.AuthID != "" {
		l[AuthLabel] = g.AuthID
	}
	if g.LimitID != "" {
		l[LimitLabel] = g.LimitID
	}
	return l
}

// authID changes with the content: a policy is replaced, never edited, so
// that nobody is let in by a half finished change.
func authID(p expose.Policy) string {
	if p.Auth+p.CORS == "" {
		return ""
	}
	return policy.Hash(p.Auth, p.CORS)
}

// limitID stays the same for shared counters, which are named after the
// policy: it is then edited in place.
func limitID(p expose.Policy) string {
	if p.Limit == "" {
		return ""
	}
	user := policy.DecodeAuth(p.Auth).User()
	if l := policy.DecodeLimit(p.Limit); l.Shared {
		return policy.Hash("fixed", l.Profile, user)
	}
	return policy.Hash(p.Limit, user)
}

// Object is a policy of Envoy Gateway.
type Object struct {
	Kind, Namespace, Name string
	Labels                map[string]string
	Spec                  map[string]any

	// Accepted and Refused come from the gateway, for the current content.
	// Both are zero while it has not said anything.
	Accepted bool
	Refused  string
	UID      string
}

// ID is unique among the objects of a namespace.
func (o Object) ID() string { return o.Kind + "/" + o.Name }

// Used tells whether a route needs the object.
func (o Object) Used(r gwv1.HTTPRoute) bool {
	label := AuthLabel
	if o.Kind == TrafficKind {
		label = LimitLabel
	}
	return o.Labels[label] != "" && r.Labels[label] == o.Labels[label] && r.Labels[ServiceLabel] == o.Labels[ServiceLabel]
}

// Same tells whether a live object says what is wanted. Fields the cluster
// filled in are not differences.
func (o Object) Same(live Object) bool {
	for k, v := range o.Labels {
		if live.Labels[k] != v {
			return false
		}
	}
	return within(o.Spec, live.Spec)
}

func within(want, live any) bool {
	switch w := want.(type) {
	case map[string]any:
		l, ok := live.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range w {
			if !within(v, l[k]) {
				return false
			}
		}
		return true
	case []any:
		l, ok := live.([]any)
		if !ok || len(l) != len(w) {
			return false
		}
		for i := range w {
			if !within(w[i], l[i]) {
				return false
			}
		}
		return true
	}
	return want == live
}

// Policies are the objects an endpoint needs.
func Policies(svc config.Service, instance string, p expose.Policy) []Object {
	var out []Object
	add := func(kind, label, id, prefix string, spec object) {
		labels := Labels(instance, svc.Name)
		labels[label] = id
		match := object{InstanceLabel: instance, ServiceLabel: svc.Name, label: id}
		spec["targetSelectors"] = []object{{"group": gwv1.GroupName, "kind": "HTTPRoute", "matchLabels": match}}
		out = append(out, Object{Kind: kind, Namespace: svc.Namespace, Name: "autoroute-" + svc.Name + prefix + id, Labels: labels, Spec: plain(spec)})
	}
	if id := authID(p); id != "" {
		add(SecurityKind, AuthLabel, id, "-a", security(p))
	}
	if id := limitID(p); id != "" {
		add(TrafficKind, LimitLabel, id, "-l", traffic(p))
	}
	return out
}

type object = map[string]any

// plain leaves only the types JSON from the cluster has, to compare the two.
func plain(o object) object {
	b, _ := json.Marshal(o)
	var out object
	_ = json.Unmarshal(b, &out)
	return out
}

// security spells out what keeps people out, even where it is the default:
// a change by hand then shows.
func security(p expose.Policy) object {
	a, out := policy.DecodeAuth(p.Auth), object{}
	if len(a.JWT) > 0 {
		var providers, rules []object
		checks := false
		for _, j := range a.JWT {
			v := object{"name": j.Name, "issuer": j.Provider.Issuer,
				"claimToHeaders": []object{{"claim": j.Provider.UserClaim, "header": policy.UserHeader}}}
			if len(j.Provider.Audiences) > 0 {
				v["audiences"] = j.Provider.Audiences
			}
			if k := j.Provider.JWKS; k.URI != "" {
				remote := object{"uri": k.URI}
				if k.Cache > 0 {
					remote["cacheDuration"] = k.Cache.Gateway()
				}
				v["remoteJWKS"] = remote
			} else {
				v["localJWKS"] = object{"type": "ValueRef", "valueRef": object{"group": "", "kind": "ConfigMap", "name": k.ConfigMap}}
			}
			switch {
			case strings.EqualFold(j.Provider.Header, "Authorization"), j.Provider.Header+j.Provider.Cookie+j.Provider.Query == "":
				// Left out, a token in the query would do too.
				v["extractFrom"] = object{"headers": []object{{"name": "Authorization", "valuePrefix": "Bearer "}}}
			case j.Provider.Header != "":
				v["extractFrom"] = object{"headers": []object{{"name": j.Provider.Header}}}
			case j.Provider.Cookie != "":
				v["extractFrom"] = object{"cookies": []string{j.Provider.Cookie}}
			default:
				v["extractFrom"] = object{"params": []string{j.Provider.Query}}
			}
			providers = append(providers, v)

			who := object{"provider": j.Name}
			var claims []object
			for _, c := range j.Provider.Claims {
				kind := "String"
				if c.Array {
					kind = "StringArray"
				}
				claims = append(claims, object{"name": c.Name, "valueType": kind, "values": c.Values})
			}
			checks = checks || len(claims)+len(j.Scopes) > 0
			if len(claims)+len(j.Scopes) == 0 {
				// A rule has to ask something: this much is certain.
				claims = []object{{"name": "iss", "valueType": "String", "values": []string{j.Provider.Issuer}}}
			}
			if len(claims) > 0 {
				who["claims"] = claims
			}
			if len(j.Scopes) > 0 {
				who["scopes"] = j.Scopes
			}
			rules = append(rules, object{"name": j.Name, "action": "Allow", "principal": object{"jwt": who}})
		}
		out["jwt"] = object{"optional": false, "providers": providers}
		if checks {
			out["authorization"] = object{"defaultAction": "Deny", "rules": rules}
		}
	}
	if k := a.APIKey; k != nil {
		from := object{}
		switch {
		case k.Header != "":
			from["headers"] = []string{k.Header}
		case k.Cookie != "":
			from["cookies"] = []string{k.Cookie}
		default:
			from["params"] = []string{k.Query}
		}
		var secrets []object
		for _, s := range k.Secrets {
			secrets = append(secrets, secret(s))
		}
		out["apiKeyAuth"] = object{"credentialRefs": secrets, "extractFrom": []object{from},
			"forwardClientIDHeader": policy.ClientHeader, "sanitize": !k.Forward}
	}
	if b := a.Basic; b != nil {
		out["basicAuth"] = object{"users": secret(b.Secret), "forwardUsernameHeader": policy.LoginHeader}
	}
	if x := a.External; x != nil {
		ref := object{"group": "", "kind": "Service", "name": x.Service.Name, "port": x.Service.Port}
		if x.Service.Namespace != "" {
			ref["namespace"] = x.Service.Namespace
		}
		to := object{"backendRefs": []object{ref}}
		if x.Path != "" {
			to["path"] = x.Path
		}
		back := slices.Clone(x.ResponseHeaders)
		if x.UserHeader != "" && !slices.ContainsFunc(back, func(h string) bool { return strings.EqualFold(h, x.UserHeader) }) {
			back = append(back, x.UserHeader)
		}
		if len(back) > 0 && x.Protocol == "http" {
			to["headersToBackend"] = back
		}
		v := object{x.Protocol: to, "failOpen": false}
		if len(x.Headers) > 0 {
			v["headersToExtAuth"] = x.Headers
		}
		if x.Timeout > 0 {
			v["timeout"] = x.Timeout.Gateway()
		}
		out["extAuth"] = v
	}
	if o := a.OIDC; o != nil {
		idp := object{"issuer": o.Issuer}
		if o.TokenEndpoint != "" {
			idp["authorizationEndpoint"], idp["tokenEndpoint"] = o.AuthorizationEndpoint, o.TokenEndpoint
		}
		v := object{"provider": idp, "clientID": o.ClientID, "clientSecret": secret(o.ClientSecret),
			"redirectURL": "%REQ(x-forwarded-proto)%://%REQ(:authority)%" + o.CallbackPath, "logoutPath": o.LogoutPath,
			"forwardAccessToken": o.ForwardToken}
		if len(o.Scopes) > 0 {
			v["scopes"] = o.Scopes
		}
		out["oidc"] = v
	}
	if c := policy.DecodeCORS(p.CORS); c != nil {
		v := object{"allowOrigins": c.Origins, "allowCredentials": c.Credentials, "allowMethods": c.Methods}
		if len(c.Methods) == 0 {
			v["allowMethods"] = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}
		}
		if len(c.Headers) > 0 {
			v["allowHeaders"] = c.Headers
		}
		if len(c.ExposeHeaders) > 0 {
			v["exposeHeaders"] = c.ExposeHeaders
		}
		if c.MaxAge > 0 {
			v["maxAge"] = c.MaxAge.Gateway()
		}
		out["cors"] = v
	}
	return out
}

func secret(r config.ObjectRef) object {
	out := object{"group": "", "kind": "Secret", "name": r.Name}
	if r.Namespace != "" {
		out["namespace"] = r.Namespace
	}
	return out
}

// traffic lists one rule for each way a request can be counted. Envoy does
// not count a request that lacks what a rule counts by, so there are rules
// for those too: they share one counter.
func traffic(p expose.Policy) object {
	l, user := policy.DecodeLimit(p.Limit), policy.DecodeAuth(p.Auth).User()
	rates := l.Rates
	if user == "" {
		rates = policy.WithoutUser(rates)
	}
	var rules []object
	for _, r := range rates {
		var headers []string
		ranges := []string{""}
		for _, by := range r.By {
			switch by {
			case config.ByIP:
				ranges = []string{"0.0.0.0/0", "::/0"}
			case config.ByUser:
				headers = append(headers, user)
			default:
				headers = append(headers, strings.TrimPrefix(by, config.ByHeader))
			}
		}
		for _, cidr := range ranges {
			rule := func(headers []object) {
				who := object{}
				if len(headers) > 0 {
					who["headers"] = headers
				}
				if cidr != "" {
					who["sourceCIDR"] = object{"type": "Distinct", "value": cidr}
				}
				one := object{"limit": object{"requests": r.Requests, "unit": strings.ToUpper(r.Per[:1]) + r.Per[1:]},
					"shared": l.Shared}
				if len(who) > 0 {
					one["clientSelectors"] = []object{who}
				}
				rules = append(rules, one)
			}
			var all []object
			for _, h := range headers {
				all = append(all, object{"type": "Distinct", "name": h})
			}
			rule(all)
			for _, h := range headers {
				rule([]object{{"type": "RegularExpression", "name": h, "value": ".+", "invert": true}})
			}
		}
	}
	return object{"mergeType": "StrategicMerge", "rateLimit": object{"type": "Global", "global": object{"rules": rules}}}
}

// Park is a route without endpoints. The gateway judges a policy only when a
// route uses it, and no endpoint goes there before it has.
func Park(svc config.Service, instance string, g Group) gwv1.HTTPRoute {
	e := expose.Endpoint{Type: expose.Exact, Value: nowhere}
	return build(svc, instance, g.base(svc.Name)+"-0", []expose.Endpoint{e}, g, content{Versions: g.Versions, AuthID: g.AuthID, LimitID: g.LimitID, Auth: g.Auth})
}

// Callbacks are the paths the gateway itself answers during a login. They
// need a route with the policy of the login.
func Callbacks(p expose.Policy) []expose.Endpoint {
	o := policy.DecodeAuth(p.Auth).OIDC
	if o == nil {
		return nil
	}
	p.Limit, p.Counter = "", ""
	var out []expose.Endpoint
	for _, path := range []string{o.CallbackPath, o.LogoutPath} {
		out = append(out, expose.Endpoint{Template: "extra:login:" + path, Method: "GET", Type: expose.Exact, Value: path, Policy: p})
	}
	return out
}
