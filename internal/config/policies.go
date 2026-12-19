package config

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// None is the name that asks for no authentication, or for no rate limit.
const None = "none"

// Provider is one way to authenticate: exactly one field is set.
type Provider struct {
	JWT      *JWT      `yaml:"jwt" json:",omitempty"`
	APIKey   *APIKey   `yaml:"apiKey" json:",omitempty"`
	External *External `yaml:"external" json:",omitempty"`
	OIDC     *OIDC     `yaml:"oidc" json:",omitempty"`
	Basic    *Basic    `yaml:"basic" json:",omitempty"`
}

type JWT struct {
	Issuer    string   `yaml:"issuer"`
	Audiences []string `yaml:"audiences" json:",omitempty"`
	JWKS      JWKS     `yaml:"jwks"`
	// Header, Cookie and Query say where the token is, instead of the
	// Authorization header. At most one is set.
	Header string `yaml:"header" json:",omitempty"`
	Cookie string `yaml:"cookie" json:",omitempty"`
	Query  string `yaml:"query" json:",omitempty"`
	// UserClaim identifies the caller, for rate limits.
	UserClaim string `yaml:"userClaim"`
	// Claims every token needs, besides the scopes of the operation.
	Claims []Claim `yaml:"claims" json:",omitempty"`
}

type JWKS struct {
	URI string `yaml:"uri" json:",omitempty"`
	// ConfigMap holds the keys under "jwks", next to the service.
	ConfigMap string   `yaml:"configMap" json:",omitempty"`
	Cache     Duration `yaml:"cache" json:",omitempty"`
}

type Claim struct {
	Name   string   `yaml:"name"`
	Values []string `yaml:"values"`
	// Array tells that the claim is a list, one of which has to match.
	Array bool `yaml:"array" json:",omitempty"`
}

type APIKey struct {
	Secrets []ObjectRef `yaml:"secrets"`
	Header  string      `yaml:"header" json:",omitempty"`
	Cookie  string      `yaml:"cookie" json:",omitempty"`
	Query   string      `yaml:"query" json:",omitempty"`
	// Forward leaves the key in the request the service receives.
	Forward bool `yaml:"forward" json:",omitempty"`
}

// ObjectRef names an object; the namespace defaults to that of the service.
type ObjectRef struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace" json:",omitempty"`
}

type External struct {
	Service  ServiceRef `yaml:"service"`
	Protocol string     `yaml:"protocol"`
	// Path goes in front of the path of the request. Only for http.
	Path string `yaml:"path" json:",omitempty"`
	// Headers of the request to send, besides the standard ones.
	Headers []string `yaml:"headers" json:",omitempty"`
	// ResponseHeaders are passed on to the service. Only for http.
	ResponseHeaders []string `yaml:"responseHeaders" json:",omitempty"`
	// UserHeader of the answer identifies the caller, for rate limits.
	UserHeader string   `yaml:"userHeader" json:",omitempty"`
	Timeout    Duration `yaml:"timeout" json:",omitempty"`
}

type ServiceRef struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace" json:",omitempty"`
	Port      int    `yaml:"port"`
}

type OIDC struct {
	Issuer       string    `yaml:"issuer"`
	ClientID     string    `yaml:"clientID"`
	ClientSecret ObjectRef `yaml:"clientSecret"`
	Scopes       []string  `yaml:"scopes" json:",omitempty"`
	// AuthorizationEndpoint and TokenEndpoint are read from the issuer when
	// left out.
	AuthorizationEndpoint string `yaml:"authorizationEndpoint" json:",omitempty"`
	TokenEndpoint         string `yaml:"tokenEndpoint" json:",omitempty"`
	// CallbackPath and LogoutPath are answered by the gateway. {service} is
	// replaced: two services of one host cannot share them.
	CallbackPath string `yaml:"callbackPath"`
	LogoutPath   string `yaml:"logoutPath"`
	// ForwardToken sends the access token to the service.
	ForwardToken bool `yaml:"forwardToken" json:",omitempty"`
}

type Basic struct {
	// Secret holds ".htpasswd", with SHA hashes.
	Secret ObjectRef `yaml:"secret"`
}

const (
	ScopeEndpoint = "endpoint"
	ScopeShared   = "shared"
)

// RateLimit is a profile. Requests, Per and By are short for one limit.
type RateLimit struct {
	Scope string `yaml:"scope"`
	// Stable keeps the counters when routes change, at the price of objects of
	// its own for every endpoint. Default: with periods of an hour or more.
	Stable   *bool  `yaml:"stable"`
	Limits   []Rate `yaml:"limits"`
	Requests int    `yaml:"requests"`
	Per      string `yaml:"per"`
	By       By     `yaml:"by"`
}

type Rate struct {
	Requests int    `yaml:"requests"`
	Per      string `yaml:"per"`
	By       By     `yaml:"by" json:",omitempty"`
}

// By lists what is counted separately: ByUser, ByIP or a header. Empty means
// one counter for everybody.
type By []string

const (
	ByUser   = "user"
	ByIP     = "ip"
	ByHeader = "header:"
)

func (b *By) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*b = By{n.Value}
		return nil
	}
	return n.Decode((*[]string)(b))
}

// Periods are the values of per, shortest first.
var Periods = []string{"second", "minute", "hour", "day", "month", "year"}

type Auth struct {
	// Enabled closes every operation that does not say who may call it.
	Enabled *bool `yaml:"enabled"`
	// Schemes maps the security schemes of the document to providers with
	// another name.
	Schemes map[string]string `yaml:"schemes"`
}

type CORS struct {
	Origins       []string `yaml:"origins"`
	Methods       []string `yaml:"methods" json:",omitempty"`
	Headers       []string `yaml:"headers" json:",omitempty"`
	ExposeHeaders []string `yaml:"exposeHeaders" json:",omitempty"`
	Credentials   bool     `yaml:"credentials" json:",omitempty"`
	MaxAge        Duration `yaml:"maxAge" json:",omitempty"`
}

// Rule applies to the paths its pattern covers, written as in exclude.
type Rule struct {
	Path      string   `yaml:"path"`
	Methods   []string `yaml:"methods"`
	Auth      string   `yaml:"auth"`
	Scopes    []string `yaml:"scopes"`
	RateLimit string   `yaml:"rateLimit"`
}

// Policies tells whether the service needs anything but plain routes.
func (s Service) Policies() bool {
	return *s.Auth.Enabled || s.Limits() || s.CORS != nil
}

// Limits tells whether operations of the service can have a rate limit.
func (s Service) Limits() bool { return s.limits }

func (s *Service) policyDefaults(d Settings) {
	def(&s.Auth.Enabled, d.Auth.Enabled)
	schemes := maps.Clone(d.Auth.Schemes)
	if schemes == nil {
		schemes = map[string]string{}
	}
	maps.Copy(schemes, s.Auth.Schemes)
	s.Auth.Schemes = schemes
	def(&s.RateLimit, d.RateLimit)
	def(&s.CORS, d.CORS)
}

func (c *Config) providerDefaults() {
	defPtr(&c.Defaults.Auth.Enabled, false)
	for name, p := range c.Auth {
		if p.JWT != nil {
			def(&p.JWT.UserClaim, "sub")
		}
		if k := p.APIKey; k != nil && k.Header+k.Cookie+k.Query == "" {
			k.Header = "X-API-Key"
		}
		if p.External != nil {
			def(&p.External.Protocol, "http")
		}
		if p.OIDC != nil {
			def(&p.OIDC.CallbackPath, "/oauth2/{service}/callback")
			def(&p.OIDC.LogoutPath, "/oauth2/{service}/logout")
		}
		c.Auth[name] = p
	}
	for name, l := range c.RateLimits {
		def(&l.Scope, ScopeEndpoint)
		if l.Requests != 0 || l.Per != "" || l.By != nil {
			if l.Limits == nil {
				l.Limits = []Rate{{l.Requests, l.Per, l.By}}
				l.Requests, l.Per, l.By = 0, "", nil
			}
		}
		if l.Stable == nil {
			long := slices.ContainsFunc(l.Limits, func(r Rate) bool { return slices.Index(Periods, r.Per) >= 2 })
			l.Stable = &long
		}
		c.RateLimits[name] = l
	}
}

var (
	objectName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	token      = regexp.MustCompile("^[-A-Za-z0-9!#$%&'*+.^_`|~]{1,256}$")
	// Also the name of a JWT provider in Envoy Gateway.
	policyName = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	origin     = regexp.MustCompile(`^(\*|https?://(\*|(\*\.)?[-\w]+(\.[-\w]+)*)(:\d{1,5})?)$`)
)

type report func(format string, a ...any)

func (c *Config) validateProviders(bad report) {
	for _, name := range slices.Sorted(maps.Keys(c.Auth)) {
		p, at := c.Auth[name], "auth "+name
		if !policyName.MatchString(name) || name == None {
			bad("%s: not a valid name", at)
		}
		n := 0
		for _, set := range []bool{p.JWT != nil, p.APIKey != nil, p.External != nil, p.OIDC != nil, p.Basic != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			bad("%s: set exactly one of jwt, apiKey, external, oidc and basic", at)
			continue
		}
		address := func(field, v string) {
			u, err := url.Parse(v)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || len(v) > 253 {
				bad("%s: %s must be an http or https address of at most 253 characters", at, field)
			}
		}
		object := func(field string, r ObjectRef) {
			if !objectName.MatchString(r.Name) || r.Namespace != "" && !dnsLabel.MatchString(r.Namespace) {
				bad("%s: %s needs a valid name", at, field)
			}
		}
		place := func(header, cookie, query string) {
			set := 0
			for _, v := range []string{header, cookie, query} {
				if v != "" {
					set++
					if !token.MatchString(v) {
						bad("%s: %q is not a valid name", at, v)
					}
				}
			}
			if set > 1 {
				bad("%s: set at most one of header, cookie and query", at)
			}
		}
		switch {
		case p.JWT != nil:
			j := p.JWT
			if j.Issuer == "" || len(j.Issuer) > 253 {
				bad("%s: issuer is required, of at most 253 characters", at)
			}
			if len(j.Audiences) > 8 {
				bad("%s: at most 8 audiences are allowed", at)
			}
			if (j.JWKS.URI == "") == (j.JWKS.ConfigMap == "") {
				bad("%s: set exactly one of jwks.uri and jwks.configMap", at)
			} else if j.JWKS.URI != "" {
				address("jwks.uri", j.JWKS.URI)
			} else if !objectName.MatchString(j.JWKS.ConfigMap) {
				bad("%s: jwks.configMap is not a valid name", at)
			}
			place(j.Header, j.Cookie, j.Query)
			if len(j.Claims) > 16 {
				bad("%s: at most 16 claims are allowed", at)
			}
			for _, c := range j.Claims {
				if c.Name == "" || len(c.Values) == 0 || len(c.Values) > 128 {
					bad("%s: claims need a name and from 1 to 128 values", at)
				}
			}
		case p.APIKey != nil:
			if len(p.APIKey.Secrets) == 0 {
				bad("%s: at least one secret is required", at)
			}
			for _, s := range p.APIKey.Secrets {
				object("secrets", s)
			}
			place(p.APIKey.Header, p.APIKey.Cookie, p.APIKey.Query)
		case p.External != nil:
			x := p.External
			object("service", ObjectRef{x.Service.Name, x.Service.Namespace})
			if x.Service.Port < 1 || x.Service.Port > 65535 {
				bad("%s: service.port is missing or invalid", at)
			}
			switch x.Protocol {
			case "http":
			case "grpc":
				if x.Path != "" || len(x.ResponseHeaders) > 0 {
					bad("%s: path and responseHeaders are only for http", at)
				}
			default:
				bad("%s: protocol must be http or grpc", at)
			}
			if x.Path != "" && !pathChars.MatchString(x.Path) {
				bad("%s: path %q is not valid", at, x.Path)
			}
			for _, h := range slices.Concat(x.Headers, x.ResponseHeaders, []string{x.UserHeader}) {
				if h != "" && !token.MatchString(h) {
					bad("%s: %q is not a valid header", at, h)
				}
				if strings.HasPrefix(strings.ToLower(h), "x-autoroute-") {
					bad("%s: %s is for the identity the gateway finds itself", at, h)
				}
			}
		case p.OIDC != nil:
			o := p.OIDC
			address("issuer", o.Issuer)
			if (o.AuthorizationEndpoint == "") != (o.TokenEndpoint == "") {
				bad("%s: authorizationEndpoint and tokenEndpoint go together", at)
			} else if o.TokenEndpoint != "" {
				address("authorizationEndpoint", o.AuthorizationEndpoint)
				address("tokenEndpoint", o.TokenEndpoint)
			}
			if o.ClientID == "" {
				bad("%s: clientID is required", at)
			}
			object("clientSecret", o.ClientSecret)
			for _, v := range []string{o.CallbackPath, o.LogoutPath} {
				if !pathChars.MatchString(strings.ReplaceAll(v, "{service}", "x")) {
					bad("%s: %q is not a valid path", at, v)
				}
			}
			if o.CallbackPath == o.LogoutPath {
				bad("%s: callbackPath and logoutPath must differ", at)
			}
		case p.Basic != nil:
			object("secret", p.Basic.Secret)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.RateLimits)) {
		l, at := c.RateLimits[name], "rateLimits "+name
		if !policyName.MatchString(name) || name == None {
			bad("%s: not a valid name", at)
		}
		if l.Scope != ScopeEndpoint && l.Scope != ScopeShared {
			bad("%s: scope must be endpoint or shared", at)
		}
		if l.Requests != 0 || l.Per != "" || l.By != nil {
			bad("%s: use either limits or requests, per and by", at)
		}
		if len(l.Limits) == 0 || len(l.Limits) > 8 {
			bad("%s: from 1 to 8 limits are required", at)
		}
		for _, r := range l.Limits {
			if r.Requests < 1 || int64(r.Requests) > 1<<32-1 {
				bad("%s: requests must be at least 1", at)
			}
			if !slices.Contains(Periods, r.Per) {
				bad("%s: per must be one of %s", at, strings.Join(Periods, ", "))
			}
			seen := map[string]bool{}
			for _, b := range r.By {
				h, isHeader := strings.CutPrefix(b, ByHeader)
				if b != ByUser && b != ByIP && !(isHeader && token.MatchString(h)) {
					bad("%s: by %q is not valid, use user, ip or header:NAME", at, b)
				}
				if seen[strings.ToLower(b)] {
					bad("%s: by lists %q twice", at, b)
				}
				seen[strings.ToLower(b)] = true
			}
			if len(r.By) > 4 {
				bad("%s: by takes at most 4 keys", at)
			}
		}
	}
}

func (c *Config) validatePolicies(at string, s Service, bad report) {
	profile := func(where, name string) {
		if _, ok := c.RateLimits[name]; name != "" && name != None && !ok {
			bad("%s: %s: no rate limit is called %q", at, where, name)
		}
	}
	provider := func(where, name string, scopes []string, open bool) {
		p, ok := c.Auth[name]
		switch {
		case name == None && open:
			if len(scopes) > 0 {
				bad("%s: %s: scopes need a provider", at, where)
			}
		case !ok:
			bad("%s: %s: no auth provider is called %q", at, where, name)
		case len(scopes) > 0 && p.JWT == nil:
			bad("%s: %s: only a jwt provider can check scopes", at, where)
		case len(scopes) > 16:
			bad("%s: %s: at most 16 scopes are allowed", at, where)
		}
		if !*s.Auth.Enabled {
			bad("%s: %s: auth needs auth.enabled", at, where)
		}
	}
	for scheme, name := range s.Auth.Schemes {
		if _, ok := c.Auth[name]; !ok {
			bad("%s: auth.schemes %s: no auth provider is called %q", at, scheme, name)
		}
	}
	profile("rateLimit", s.RateLimit)
	for _, r := range s.Rules {
		where := fmt.Sprintf("rule %q", r.Path)
		if err := checkExclude(r.Path); err != nil {
			bad("%s: %s: %w", at, where, err)
		}
		if r.Auth == "" && r.RateLimit == "" {
			bad("%s: %s: needs auth or rateLimit", at, where)
		}
		if r.Auth != "" {
			provider(where, r.Auth, r.Scopes, false)
		} else if len(r.Scopes) > 0 {
			bad("%s: %s: scopes need auth", at, where)
		}
		profile(where, r.RateLimit)
		for _, m := range r.Methods {
			if !slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS", "TRACE", "PATCH"}, m) {
				bad("%s: %s: method %q is not valid", at, where, m)
			}
		}
	}
	for _, e := range s.ExtraPaths {
		where := fmt.Sprintf("extraPaths %q", e.Value)
		if e.Auth != "" {
			provider(where, e.Auth, e.Scopes, true)
		} else if *s.Auth.Enabled {
			bad("%s: %s: say who may call it with auth: a provider, or %s", at, where, None)
		}
		profile(where, e.RateLimit)
	}
	if s.CORS != nil {
		if len(s.CORS.Origins) == 0 {
			bad("%s: cors.origins is required", at)
		}
		for _, o := range s.CORS.Origins {
			if !origin.MatchString(o) {
				bad("%s: cors.origins %q is not valid", at, o)
			}
			// Any site could then act in the name of its visitors.
			if s.CORS.Credentials && (o == "*" || strings.HasSuffix(o, "//*")) {
				bad("%s: cors.credentials is not allowed for every origin", at)
			}
		}
	}
}
