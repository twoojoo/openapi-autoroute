// Package policy decides who may call each operation and how often, from what
// the document says and what the configuration demands. It has no I/O.
package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// These carry the caller to the rate limits, and to the service. Each way to
// authenticate has its own: Envoy clears the header of tokens on every
// request, also when someone else has just written it.
const (
	UserHeader   = "X-Autoroute-User"   // from a token
	ClientHeader = "X-Autoroute-Client" // from an API key
	LoginHeader  = "X-Autoroute-Login"  // from a password
)

// Auth is what a caller needs: everything that is set. With several JWT, a
// token for any of them will do.
type Auth struct {
	JWT      []JWT            `json:",omitempty"`
	APIKey   *config.APIKey   `json:",omitempty"`
	External *config.External `json:",omitempty"`
	OIDC     *config.OIDC     `json:",omitempty"`
	Basic    *config.Basic    `json:",omitempty"`
}

type JWT struct {
	Name     string
	Provider config.JWT
	Scopes   []string `json:",omitempty"`
}

// Limit is a rate limit profile in use.
type Limit struct {
	Profile string
	Shared  bool `json:",omitempty"`
	Rates   []config.Rate
}

// Policies are kept as text, to be compared and stored.
func encode(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// DecodeAuth reads the Auth of an expose.Policy. Empty text is nobody asked.
func DecodeAuth(s string) (a Auth) {
	_ = json.Unmarshal([]byte(s), &a)
	return a
}

func DecodeLimit(s string) (l Limit) {
	_ = json.Unmarshal([]byte(s), &l)
	return l
}

func DecodeCORS(s string) *config.CORS {
	var c *config.CORS
	_ = json.Unmarshal([]byte(s), &c)
	return c
}

// Hash gives short names to texts.
func Hash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:5])
}

// User is the header that identifies the caller, empty when nothing does.
func (a Auth) User() string {
	switch {
	case len(a.JWT) > 0:
		return UserHeader
	case a.APIKey != nil:
		return ClientHeader
	case a.Basic != nil:
		return LoginHeader
	case a.External != nil:
		return a.External.UserHeader
	}
	return ""
}

// Forged lists our headers that the gateway does not write for a: whatever
// they say comes from the caller.
func (a Auth) Forged() []string {
	var out []string
	if len(a.JWT) == 0 {
		out = append(out, UserHeader)
	}
	if a.APIKey == nil {
		out = append(out, ClientHeader)
	}
	if a.Basic == nil {
		out = append(out, LoginHeader)
	}
	return out
}

// Names lists what is asked, for people.
func (a Auth) Names() string {
	var out, any []string
	for _, j := range a.JWT {
		n := "jwt " + j.Name
		if len(j.Scopes) > 0 {
			n += "(" + strings.Join(j.Scopes, " ") + ")"
		}
		any = append(any, n)
	}
	if len(any) > 0 {
		out = append(out, strings.Join(any, " or "))
	}
	for _, k := range []struct {
		name string
		set  bool
	}{{"api key", a.APIKey != nil}, {"external", a.External != nil}, {"oidc", a.OIDC != nil}, {"basic", a.Basic != nil}} {
		if k.set {
			out = append(out, k.name)
		}
	}
	return strings.Join(out, " + ")
}

// Resolver applies the configuration of one service.
type Resolver struct {
	cfg  *config.Config
	svc  config.Service
	cors string
}

func New(cfg *config.Config, svc config.Service) *Resolver {
	r := &Resolver{cfg: cfg, svc: svc}
	if svc.CORS != nil {
		r.cors = encode(svc.CORS)
	}
	return r
}

// Preflight is for the OPTIONS requests browsers send, without credentials.
func (r *Resolver) Preflight() expose.Policy { return expose.Policy{CORS: r.cors} }

// Fences are the paths that rules talk about: a parameter of an operation the
// rule does not cover must not reach them.
func (r *Resolver) Fences() []expose.Fence {
	var out []expose.Fence
	for _, rule := range r.svc.Rules {
		out = append(out, expose.Fence{Path: rule.Path, Methods: rule.Methods, Soft: rule.Auth == ""})
	}
	return out
}

// Resolve tells what an operation needs. An error means that it cannot be
// published.
func (r *Resolver) Resolve(op spec.Operation) (expose.Policy, error) {
	var says spec.Access
	if op.Access != nil {
		says = *op.Access
	}
	out := expose.Policy{CORS: r.cors}
	if says.Bad != "" && (*r.svc.Auth.Enabled || strings.HasPrefix(says.Bad, "x-")) {
		return out, errors.New(says.Bad)
	}
	var auth Auth
	if *r.svc.Auth.Enabled {
		var err error
		if auth, err = r.auth(op, says); err != nil {
			return out, err
		}
	} else if says.Direct && len(says.Any) > 0 {
		return out, fmt.Errorf("%s asks for authentication, but auth.enabled is off", spec.AuthKey)
	}
	return r.finish(out, auth, says.Limit, op)
}

// Extra is like Resolve, for a path of the configuration.
func (r *Resolver) Extra(e config.ExtraPath) (expose.Policy, error) {
	out := expose.Policy{CORS: r.cors}
	var auth Auth
	if e.Auth != "" && e.Auth != config.None {
		if err := r.add(&auth, e.Auth, e.Scopes); err != nil {
			return out, err
		}
	}
	return r.finish(out, auth, e.RateLimit, spec.Operation{Method: "*", Path: e.Type + " " + e.Value})
}

func (r *Resolver) finish(out expose.Policy, auth Auth, profile string, op spec.Operation) (expose.Policy, error) {
	if !reflect.DeepEqual(auth, Auth{}) {
		out.Auth = encode(auth)
	}
	chosen := profile != ""
	if !chosen {
		profile = r.svc.RateLimit
	}
	for _, rule := range r.covering(op) {
		if rule.RateLimit != "" {
			profile, chosen = rule.RateLimit, true
			break
		}
	}
	if profile == "" || profile == config.None {
		return out, nil
	}
	p, ok := r.cfg.RateLimits[profile]
	if !ok {
		return out, fmt.Errorf("no rate limit is called %q", profile)
	}
	rates := p.Limits
	if auth.User() == "" && slices.ContainsFunc(rates, func(x config.Rate) bool { return slices.Contains(x.By, config.ByUser) }) {
		if chosen {
			return out, fmt.Errorf("rate limit %q counts by user, and nothing here identifies one", profile)
		}
		rates = WithoutUser(rates) // the default is for every kind of operation
	}
	l := Limit{Profile: profile, Shared: p.Scope == config.ScopeShared, Rates: rates}
	if !l.Shared && *p.Stable {
		out.Counter = op.Method + " " + expose.Shape(op.Path)
	}
	out.Limit = encode(l)
	return out, nil
}

// WithoutUser counts by address what cannot be counted by user.
func WithoutUser(in []config.Rate) []config.Rate {
	out := slices.Clone(in)
	for i, x := range out {
		if !slices.Contains(x.By, config.ByUser) {
			continue
		}
		by := config.By{config.ByIP}
		for _, b := range x.By {
			if b != config.ByUser && b != config.ByIP {
				by = append(by, b)
			}
		}
		out[i].By = by
	}
	return out
}

func (r *Resolver) covering(op spec.Operation) []config.Rule {
	var out []config.Rule
	for _, rule := range r.svc.Rules {
		if (len(rule.Methods) == 0 || slices.Contains(rule.Methods, op.Method)) && expose.Excluded([]string{rule.Path}, op.Path) {
			out = append(out, rule)
		}
	}
	return out
}

func (r *Resolver) auth(op spec.Operation, says spec.Access) (Auth, error) {
	var a Auth
	switch {
	case len(says.Any) == 1:
		need := says.Any[0]
		for _, name := range slices.Sorted(maps.Keys(need)) {
			if err := r.add(&a, r.provider(name, says.Direct), need[name]); err != nil {
				return a, err
			}
		}
	case len(says.Any) > 1:
		for _, need := range says.Any {
			if len(need) == 0 {
				return a, errors.New("optional authentication is not supported: choose with " + spec.AuthKey)
			}
			for name, scopes := range need {
				var one Auth
				if err := r.add(&one, r.provider(name, says.Direct), scopes); err != nil {
					return a, err
				}
				if len(need) > 1 || len(one.JWT) == 0 {
					return a, errors.New("only jwt providers can be alternatives to each other: choose one with " + spec.AuthKey)
				}
				a.JWT = append(a.JWT, one.JWT[0])
			}
		}
		if len(a.JWT) > 4 {
			return a, errors.New("at most 4 alternatives are supported")
		}
		for i, j := range a.JWT {
			if slices.ContainsFunc(a.JWT[:i], func(o JWT) bool { return o.Name == j.Name }) {
				return a, fmt.Errorf("provider %q is an alternative to itself", j.Name)
			}
		}
		slices.SortFunc(a.JWT, func(x, y JWT) int { return strings.Compare(x.Name, y.Name) })
	}
	ruled := false
	for _, rule := range r.covering(op) {
		if rule.Auth == "" {
			continue
		}
		ruled = true
		if i := slices.IndexFunc(a.JWT, func(j JWT) bool { return j.Name == rule.Auth }); i >= 0 {
			// Of several alternatives, only the one the rule wants is left.
			j := a.JWT[i]
			j.Scopes = union(j.Scopes, rule.Scopes)
			a.JWT = []JWT{j}
			continue
		}
		if err := r.add(&a, rule.Auth, rule.Scopes); err != nil {
			return a, fmt.Errorf("rule %s: %w", rule.Path, err)
		}
	}
	if !says.Declared && !ruled {
		return a, fmt.Errorf("the document does not say who may call it: add security, or %s: %s", spec.AuthKey, spec.None)
	}
	for _, j := range a.JWT {
		if len(j.Scopes) > 16 {
			return a, errors.New("more than 16 scopes")
		}
	}
	return a, nil
}

func (r *Resolver) provider(name string, direct bool) string {
	if to, ok := r.svc.Auth.Schemes[name]; ok && !direct {
		return to
	}
	return name
}

// add demands one more provider.
func (r *Resolver) add(a *Auth, name string, scopes []string) error {
	p, ok := r.cfg.Auth[name]
	if !ok {
		return fmt.Errorf("no auth provider is called %q", name)
	}
	if len(scopes) > 0 && p.JWT == nil {
		return fmt.Errorf("provider %q cannot check scopes, only jwt can", name)
	}
	before := *a
	taken := false
	switch {
	case p.JWT != nil:
		taken = len(a.JWT) > 0
		a.JWT = []JWT{{name, *p.JWT, union(scopes, nil)}}
	case p.APIKey != nil:
		taken, a.APIKey = a.APIKey != nil, p.APIKey
	case p.External != nil:
		taken, a.External = a.External != nil, p.External
	case p.OIDC != nil:
		o := *p.OIDC
		o.CallbackPath = strings.ReplaceAll(o.CallbackPath, "{service}", r.svc.Name)
		o.LogoutPath = strings.ReplaceAll(o.LogoutPath, "{service}", r.svc.Name)
		taken, a.OIDC = a.OIDC != nil, &o
	case p.Basic != nil:
		taken, a.Basic = a.Basic != nil, p.Basic
	}
	if taken {
		old, now := before, *a
		if reflect.DeepEqual(old, now) { // asked for twice
			return nil
		}
		return fmt.Errorf("provider %q cannot be added to another of the same kind", name)
	}
	if a.OIDC != nil && !reflect.DeepEqual(*a, Auth{OIDC: a.OIDC}) {
		return errors.New("oidc cannot be combined with other providers")
	}
	uses := 0
	for _, j := range a.JWT {
		if j.Provider.Cookie+j.Provider.Query == "" && (j.Provider.Header == "" || strings.EqualFold(j.Provider.Header, "Authorization")) {
			uses = 1
		}
	}
	if a.Basic != nil {
		uses++
	}
	if a.APIKey != nil && strings.EqualFold(a.APIKey.Header, "Authorization") {
		uses++
	}
	if uses > 1 {
		return errors.New("two providers read the Authorization header")
	}
	return nil
}

func union(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// Tighter tells whether a lets in nobody that b keeps out. Both are the Auth
// of an expose.Policy. Two different ways to authenticate do not compare.
func Tighter(a, b string) bool {
	if a == b || b == "" {
		return true
	}
	if a == "" {
		return false
	}
	x, y := DecodeAuth(a), DecodeAuth(b)
	for _, j := range x.JWT {
		if len(y.JWT) > 0 && !slices.ContainsFunc(y.JWT, func(o JWT) bool {
			return o.Name == j.Name && reflect.DeepEqual(o.Provider, j.Provider) &&
				!slices.ContainsFunc(o.Scopes, func(s string) bool { return !slices.Contains(j.Scopes, s) })
		}) {
			return false
		}
	}
	return (len(y.JWT) == 0 || len(x.JWT) > 0) &&
		(y.APIKey == nil || reflect.DeepEqual(x.APIKey, y.APIKey)) &&
		(y.External == nil || reflect.DeepEqual(x.External, y.External)) &&
		(y.OIDC == nil || reflect.DeepEqual(x.OIDC, y.OIDC)) &&
		(y.Basic == nil || reflect.DeepEqual(x.Basic, y.Basic))
}

// String describes a limit, for people.
func (l Limit) String() string {
	var rates []string
	for _, r := range l.Rates {
		s := fmt.Sprintf("%d/%s", r.Requests, r.Per)
		if len(r.By) > 0 {
			s += " by " + strings.Join(r.By, "+")
		}
		rates = append(rates, s)
	}
	out := l.Profile + " " + strings.Join(rates, ", ")
	if l.Shared {
		out += " shared"
	}
	return out
}
