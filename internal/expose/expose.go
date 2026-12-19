// Package expose decides which operations become public and how each one is
// matched. It has no I/O: same input, same routes.
package expose

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// MaxPathValue is the longest path value Gateway API accepts.
const MaxPathValue = 1024

const (
	Exact  = "Exact"
	Prefix = "PathPrefix"
	Regex  = "RegularExpression"
)

// Operation is an operation with its exposure already decided.
type Operation struct {
	spec.Operation
	Public bool
	Policy Policy
}

// Policy is who may call an endpoint and how often. It is made by package
// policy; here it only matters how two of them compare.
type Policy struct {
	Auth, CORS, Limit string
	// Counter is set when the endpoint needs counters of its own.
	Counter string
}

// Fence is a path that only operations it covers may reach. An empty Methods
// is every method.
type Fence struct {
	Path    string
	Methods []string
	// Soft is for rules that are not about authentication.
	Soft bool
}

// Endpoint is one match of a route. An empty Method matches every method.
type Endpoint struct {
	Template string
	Method   string
	Type     string
	Value    string
	// Timeout of the request, empty when left to the gateway.
	Timeout string
	Policy  Policy
}

// Skipped is a public operation that was not published.
type Skipped struct {
	Method, Template, Reason string
}

type Options struct {
	Exclude       []string
	ParamPatterns map[string]string
	Preflight     bool
	Strict        bool
	Timeout       string
	// Private lists operations private in other running versions.
	Private []Operation
	// Public lists the public operations of every running version. Only those
	// with another policy matter.
	Public []Operation
	Fences []Fence
	// PreflightPolicy is for the OPTIONS requests added by Preflight.
	PreflightPolicy Policy
	// Tighter tells whether the first Auth lets in nobody that the second
	// keeps out. Required when operations have an Auth.
	Tighter func(a, b string) bool
}

// Excluded tells whether an exclude pattern covers the path template.
func Excluded(exclude []string, template string) bool {
	segs := strings.Split(strings.TrimPrefix(template, "/"), "/")
	for _, e := range exclude {
		if covers(strings.Split(strings.TrimPrefix(e, "/"), "/"), segs) {
			return true
		}
	}
	return false
}

func covers(pattern, segs []string) bool {
	for i, p := range pattern {
		if p == "**" {
			return true
		}
		if i >= len(segs) {
			return false
		}
		if !isWild(p) && !strings.EqualFold(p, segs[i]) {
			return false
		}
	}
	return len(pattern) == len(segs)
}

func unknown(segs []segment) string {
	for _, s := range segs {
		if s.unknown != "" {
			return s.unknown
		}
	}
	return ""
}

func isWild(p string) bool { return p == "*" || strings.HasPrefix(p, "{") }

// blocker is a private path that a public parameter could let through.
type blocker struct {
	name   string
	method string // empty: every method
	segs   []segment
	open   bool // anything may follow
	// elsewhere is the shape of a path private in another version only. This
	// version may publish that very path, to its own pods.
	elsewhere string
	// policy is set when the path is public. It only gets in the way of
	// operations with another one.
	policy *Policy
	// fence is the pattern of a Fence: those inside are not concerned.
	fence string
	// soft paths are kept apart when possible, for limits to count right, but
	// are no reason not to publish.
	soft bool
}

// Resolved is how a public operation is matched.
type Resolved struct {
	Operation
	Type, Value string
}

// Build turns public operations into the matches of a route.
func Build(ops []Operation, opt Options) ([]Endpoint, []Skipped) {
	resolved, skipped := Resolve(ops, opt)
	var out []Endpoint
	seen := map[Endpoint]bool{}
	for _, e := range Endpoints(resolved, ops, opt) {
		if !seen[e.Endpoint] {
			seen[e.Endpoint] = true
			out = append(out, e.Endpoint)
		}
	}
	Sort(out)
	return out, skipped
}

// ForOperation is an endpoint with the operation it is there for: they differ
// in the method when the endpoint is a preflight.
type ForOperation struct {
	Endpoint
	Operation Operation
}

// Endpoints lists the matches of resolved operations, with their preflights.
func Endpoints(resolved []Resolved, ops []Operation, opt Options) []ForOperation {
	declaresOptions := map[string]bool{}
	for _, o := range ops {
		if o.Method == "OPTIONS" {
			declaresOptions[o.Path] = true
		}
	}
	var out []ForOperation
	for _, r := range resolved {
		out = append(out, ForOperation{Endpoint{r.Path, r.Method, r.Type, r.Value, opt.Timeout, r.Policy}, r.Operation})
		if opt.Preflight && !declaresOptions[r.Path] {
			out = append(out, ForOperation{Endpoint{r.Path, "OPTIONS", r.Type, r.Value, opt.Timeout, opt.PreflightPolicy}, r.Operation})
		}
	}
	return out
}

func Sort(eps []Endpoint) {
	sort.Slice(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		if a.Template != b.Template {
			return a.Template < b.Template
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		return a.Value < b.Value
	})
}

var anyParam = regexp.MustCompile(`\{[^{}]*\}`)

// Shape is a path without the names of its parameters.
func Shape(path string) string { return anyParam.ReplaceAllString(path, "{}") }

// Accepts tells whether wide takes every path that narrow takes. The two must
// have the same shape.
func Accepts(wide, narrow Operation, patterns map[string]string) bool {
	w, err1 := parse(wide.Operation, patterns)
	n, err2 := parse(narrow.Operation, patterns)
	if err1 != nil || err2 != nil || len(w) != len(n) {
		return false
	}
	for i := range w {
		if w[i].mixed != n[i].mixed || !includes(w[i].kind, n[i].kind) {
			return false
		}
	}
	return true
}

func includes(wide, narrow spec.Param) bool {
	switch {
	case wide.Kind == "":
		return true
	case wide.Kind == "enum" && narrow.Kind == "enum":
		return len(without(narrow.Enum, wide.Enum)) == 0
	case wide.Kind == "number" && narrow.Kind == "integer":
		return true
	}
	return wide.Kind == narrow.Kind && wide.Kind != "enum"
}

// Resolve decides how each public operation is matched. A parameter such as
// /orders/{id} would also match a private /orders/export: that word is carved
// out of the regex. When that cannot be done exactly the operation is left
// out, never published too wide.
func Resolve(ops []Operation, opt Options) ([]Resolved, []Skipped) {
	type parsed struct {
		Operation
		segs []segment
	}
	var public []parsed
	var blockers []blocker
	var skipped []Skipped

	block := func(o Operation, foreign bool) {
		b := unparsed(o)
		if segs, err := parse(o.Operation, opt.ParamPatterns); err == nil {
			b = blocker{name: o.Method + " " + o.Path, method: o.Method, segs: segs}
		}
		if foreign {
			b.elsewhere = Shape(o.Path)
		}
		blockers = append(blockers, b)
	}
	for _, o := range ops {
		if !o.Public || Excluded(opt.Exclude, o.Path) {
			block(o, false)
			continue
		}
		segs, err := parse(o.Operation, opt.ParamPatterns)
		switch {
		case err != nil:
			skipped = append(skipped, Skipped{o.Method, o.Path, err.Error()})
		case opt.Strict && unknown(segs) != "":
			skipped = append(skipped, Skipped{o.Method, o.Path, fmt.Sprintf(
				"strict: parameter %q has no format, give it one in the document or with paramPatterns", unknown(segs))})
		default:
			public = append(public, parsed{o, segs})
		}
	}
	for _, o := range opt.Private {
		block(o, true)
	}
	for _, e := range opt.Exclude {
		blockers = append(blockers, pattern("exclude "+e, e))
	}
	// A parameter must not lead around the policy of another operation:
	// /orders/{id}, open, also matches /orders/Export, and the service may
	// take that for /orders/export, which is not.
	protected := false
	for _, f := range opt.Fences {
		protected = true
		b := pattern("rule "+f.Path, f.Path)
		b.fence, b.soft = f.Path, f.Soft
		for _, m := range f.Methods {
			b.method = m
			blockers = append(blockers, b)
		}
		if len(f.Methods) == 0 {
			blockers = append(blockers, b)
		}
	}
	guard := func(o Operation, segs []segment) {
		protected = true
		blockers = append(blockers, blocker{name: o.Method + " " + o.Path + " (another policy)", method: o.Method, segs: segs, elsewhere: Shape(o.Path), policy: &o.Policy})
	}
	policies := map[[2]string]bool{}
	for _, o := range public {
		policies[[2]string{o.Policy.Auth, o.Policy.Limit}] = true
	}
	for _, o := range opt.Public {
		policies[[2]string{o.Policy.Auth, o.Policy.Limit}] = true
	}
	if len(policies) > 1 {
		done := map[string]bool{}
		for _, o := range public {
			done[o.Method+" "+o.Path] = true
			guard(o.Operation, o.segs)
		}
		for _, o := range opt.Public {
			if k := o.Method + " " + o.Path; !done[k] && !Excluded(opt.Exclude, o.Path) {
				done[k] = true
				if segs, err := parse(o.Operation, opt.ParamPatterns); err == nil {
					guard(o, segs)
				}
			}
		}
	}

	var out []Resolved
	for _, o := range public {
		relevant := blockers
		if len(opt.Private) > 0 || protected {
			shape := Shape(o.Path)
			relevant = nil
			for _, b := range blockers {
				if b.method != "" && b.method != o.Method || b.elsewhere == shape ||
					b.fence != "" && Excluded([]string{b.fence}, o.Path) {
					continue
				}
				if b.policy != nil {
					if b.policy.Auth == o.Policy.Auth && b.policy.Limit == o.Policy.Limit {
						continue
					}
					same := b.policy.Auth == o.Policy.Auth
					b.soft = same || opt.Tighter(o.Policy.Auth, b.policy.Auth)
					// Where two templates cross, as /a/{x} and /{y}/b do, one
					// has to step aside, not both: the more open one, or else
					// the one most routers would not choose.
					if b.soft && crosses(b.segs, o.segs) && (!same || literals(o.segs) > literals(b.segs)) {
						continue
					}
				}
				relevant = append(relevant, b)
			}
		}
		typ, value, err := match(o.Method, o.segs, relevant)
		if err != nil && protected {
			hard := relevant[:0]
			for _, b := range relevant {
				if !b.soft {
					hard = append(hard, b)
				}
			}
			typ, value, err = match(o.Method, o.segs, hard)
		}
		if err != nil {
			why := err.Error()
			if protected {
				if _, _, plain := match(o.Method, o.segs, withoutPolicies(relevant)); plain == nil {
					why += ": here a path with another policy counts as private"
				}
			}
			skipped = append(skipped, Skipped{o.Method, o.Path, why})
			continue
		}
		out = append(out, Resolved{o.Operation, typ, value})
	}
	sort.Slice(skipped, func(i, j int) bool {
		a, b := skipped[i], skipped[j]
		return a.Template+" "+a.Method < b.Template+" "+b.Method
	})
	return out, skipped
}

// crosses tells whether segs has a literal where other, which it
// overlaps, has a parameter.
func crosses(other, segs []segment) bool {
	_, hit, err := overlap(other, blocker{segs: segs})
	return hit || err != nil
}

// literals orders templates the way routers do: text wins, from the left.
func literals(segs []segment) string {
	out := ""
	for _, s := range segs {
		if s.isLiteral() {
			out += "1"
		} else {
			out += "0"
		}
	}
	return out
}

func withoutPolicies(in []blocker) []blocker {
	var out []blocker
	for _, b := range in {
		if b.policy == nil && b.fence == "" {
			out = append(out, b)
		}
	}
	return out
}

func pattern(name, path string) blocker {
	b := blocker{name: name}
	for _, s := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		switch {
		case s == "**":
			b.open = true
		case isWild(s):
			b.segs = append(b.segs, segment{param: true})
		default:
			b.segs = append(b.segs, segment{literal: s})
		}
	}
	return b
}

// unparsed covers a private path we cannot read: its literal segments are kept
// and everything else is treated as a wildcard.
func unparsed(o Operation) blocker {
	b := blocker{name: o.Method + " " + o.Path, method: o.Method}
	for _, s := range strings.Split(strings.TrimPrefix(o.Path, "/"), "/") {
		if strings.ContainsAny(s, "*+") && strings.Contains(s, "{") {
			b.open = true
			break
		}
		if strings.ContainsAny(s, "{}") {
			b.segs = append(b.segs, segment{param: true})
		} else {
			b.segs = append(b.segs, segment{literal: s})
		}
	}
	return b
}

func match(method string, segs []segment, blockers []blocker) (typ, value string, err error) {
	exact := true
	for _, s := range segs {
		exact = exact && s.isLiteral()
	}
	if exact {
		parts := make([]string, len(segs))
		for i, s := range segs {
			parts[i] = s.literal
		}
		value = "/" + strings.Join(parts, "/")
		if len(value) > MaxPathValue {
			return "", "", fmt.Errorf("path longer than %d characters", MaxPathValue)
		}
		return Exact, value, nil
	}

	refuse := make([][]string, len(segs))
	for _, b := range blockers {
		if b.method != "" && b.method != method {
			continue
		}
		at, hit, err := overlap(segs, b)
		if err != nil {
			return "", "", err
		}
		if hit {
			refuse[at] = append(refuse[at], b.segs[at].literal)
		}
	}

	var re strings.Builder
	re.WriteByte('^')
	for i, s := range segs {
		re.WriteByte('/')
		switch {
		case s.isLiteral():
			re.WriteString(regexp.QuoteMeta(s.literal))
		case s.mixed != "":
			re.WriteString(s.mixed)
		case len(refuse[i]) == 0:
			re.WriteString(regexOf(s.kind))
		case s.kind.Kind == "enum":
			kept := without(s.kind.Enum, refuse[i])
			if len(kept) == 0 {
				return "", "", fmt.Errorf("every value of the parameter is a private path")
			}
			re.WriteString(regexOf(spec.Param{Kind: "enum", Enum: kept}))
		case s.kind.Kind != "":
			return "", "", fmt.Errorf("the %s parameter also matches the private path segment %q", s.kind.Kind, refuse[i][0])
		default:
			re.WriteString(notWords(refuse[i]))
		}
	}
	re.WriteByte('$')
	if re.Len() > MaxPathValue {
		return "", "", fmt.Errorf("too many private paths under the same parameter: give it a format, in the document or with paramPatterns")
	}
	return Regex, re.String(), nil
}

// overlap finds the parameter of a public path where a private path has to be
// carved out. hit is false when the two never match the same request, or when
// the public path is the more specific one.
func overlap(pub []segment, b blocker) (at int, hit bool, err error) {
	if len(pub) < len(b.segs) || (len(pub) > len(b.segs) && !b.open) {
		return 0, false, nil
	}
	var where []int
	awkward, narrower := false, b.open
	for i, p := range b.segs {
		e := pub[i]
		switch {
		case e.isLiteral() && p.isLiteral():
			if !strings.EqualFold(e.literal, p.literal) {
				return 0, false, nil
			}
		case e.isLiteral():
			if !p.couldMatch(e.literal) {
				return 0, false, nil
			}
			narrower = true
		case p.isLiteral():
			if !e.couldMatch(p.literal) {
				return 0, false, nil
			}
			where = append(where, i)
			awkward = awkward || e.mixed != ""
		case e.mixed != "" || p.mixed != "":
			// Two partial patterns: whether they meet is not worth guessing.
			awkward = true
		}
	}
	switch {
	case awkward:
		return 0, false, fmt.Errorf("overlaps the private path %s inside a segment", b.name)
	case len(where) == 1:
		return where[0], true, nil
	case len(where) > 1:
		return 0, false, fmt.Errorf("overlaps the private path %s on several parameters", b.name)
	case narrower:
		return 0, false, nil
	}
	return 0, false, fmt.Errorf("has the same shape as the private path %s", b.name)
}

func without(all, drop []string) []string {
	var out []string
next:
	for _, v := range all {
		for _, d := range drop {
			if strings.EqualFold(v, d) {
				continue next
			}
		}
		out = append(out, v)
	}
	return out
}
