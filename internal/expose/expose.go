// Package expose decides which operations become public and how each one is
// matched. It has no I/O: same input, same routes.
package expose

import (
	"fmt"
	"regexp"
	"slices"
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
}

// Endpoint is one match of a route. An empty Method matches every method.
type Endpoint struct {
	Template string
	Method   string
	Type     string
	Value    string
	// Timeout of the request, empty when left to the gateway.
	Timeout string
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
		out = append(out, ForOperation{Endpoint{r.Path, r.Method, r.Type, r.Value, opt.Timeout}, r.Operation})
		if opt.Preflight && !declaresOptions[r.Path] {
			out = append(out, ForOperation{Endpoint{r.Path, "OPTIONS", r.Type, r.Value, opt.Timeout}, r.Operation})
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
		b := blocker{name: "exclude " + e}
		for _, s := range strings.Split(strings.TrimPrefix(e, "/"), "/") {
			switch {
			case s == "**":
				b.open = true
			case isWild(s):
				b.segs = append(b.segs, segment{param: true})
			default:
				b.segs = append(b.segs, segment{literal: s})
			}
		}
		blockers = append(blockers, b)
	}

	var out []Resolved
	for _, o := range public {
		relevant := blockers
		if len(opt.Private) > 0 {
			shape := Shape(o.Path)
			relevant = slices.DeleteFunc(slices.Clone(blockers), func(b blocker) bool { return b.elsewhere == shape })
		}
		typ, value, err := match(o.Method, o.segs, relevant)
		if err != nil {
			skipped = append(skipped, Skipped{o.Method, o.Path, err.Error()})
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
