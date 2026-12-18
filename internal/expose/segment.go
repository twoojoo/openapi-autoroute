package expose

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// segment is one part of a path template, between two slashes.
type segment struct {
	literal string     // set when the segment has no parameter
	param   bool       // the whole segment is one parameter
	mixed   string     // regex of a segment mixing text and parameters
	kind    spec.Param // what the parameter can contain
	unknown string     // name of a parameter nobody gave a format to
}

func (s segment) isLiteral() bool { return !s.param && s.mixed == "" }

var (
	paramRe = regexp.MustCompile(`\{([^{}]*)\}`)

	// The characters Gateway API accepts in an Exact value.
	literalRe = regexp.MustCompile(`^(?:[-A-Za-z0-9._~!$&'()*+,;=:@]|%[0-9a-fA-F]{2})*$`)

	kindRegex = map[string]string{
		"uuid":    `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`,
		"integer": `-?[0-9]+`,
		"number":  `-?[0-9]+(?:\.[0-9]+)?`,
		"date":    `[0-9]{4}-[0-9]{2}-[0-9]{2}`,
		"boolean": `(?:true|false)`,
	}
)

func regexOf(p spec.Param) string {
	if p.Kind == "enum" {
		q := make([]string, len(p.Enum))
		for i, e := range p.Enum {
			q[i] = regexp.QuoteMeta(e)
		}
		return "(?:" + strings.Join(q, "|") + ")"
	}
	if r, ok := kindRegex[p.Kind]; ok {
		return r
	}
	return `[^/]+`
}

// parse splits a path template. patterns, from the configuration, win over
// what the document declares.
func parse(op spec.Operation, patterns map[string]string) ([]segment, error) {
	var out []segment
	for _, raw := range strings.Split(strings.TrimPrefix(op.Path, "/"), "/") {
		names := paramRe.FindAllStringSubmatch(raw, -1)
		rest := paramRe.ReplaceAllString(raw, "")
		if !literalRe.MatchString(rest) {
			return nil, fmt.Errorf("segment %q has characters a route cannot match", raw)
		}
		if len(names) == 0 {
			out = append(out, segment{literal: raw})
			continue
		}
		kinds, unknown := make([]spec.Param, len(names)), ""
		for i, n := range names {
			if n[1] == "" || strings.ContainsAny(n[1], "*+") {
				return nil, fmt.Errorf("parameter %q is not supported", n[0])
			}
			var deliberate bool
			kinds[i], deliberate = kindFor(n[1], op.Params[n[1]], patterns)
			if kinds[i].Kind == "" && !deliberate {
				unknown = n[1]
			}
		}
		if raw == names[0][0] {
			out = append(out, segment{param: true, kind: kinds[0], unknown: unknown})
			continue
		}
		var re strings.Builder
		last := 0
		for i, loc := range paramRe.FindAllStringIndex(raw, -1) {
			re.WriteString(regexp.QuoteMeta(raw[last:loc[0]]))
			re.WriteString(regexOf(kinds[i]))
			last = loc[1]
		}
		re.WriteString(regexp.QuoteMeta(raw[last:]))
		out = append(out, segment{mixed: re.String(), unknown: unknown})
	}
	// "//" and dot segments are normalised by gateways and never match.
	for i, s := range out {
		if s.isLiteral() && (s.literal == "." || s.literal == ".." || (s.literal == "" && i != len(out)-1)) {
			return nil, fmt.Errorf("empty or dot segment")
		}
	}
	return out, nil
}

// kindFor applies the most specific matching pattern: longest first, then
// alphabetical, so the result never depends on map order. deliberate is true
// when the configuration decided.
func kindFor(name string, declared spec.Param, patterns map[string]string) (kind spec.Param, deliberate bool) {
	globs := make([]string, 0, len(patterns))
	for g := range patterns {
		globs = append(globs, g)
	}
	sort.Slice(globs, func(i, j int) bool {
		if len(globs[i]) != len(globs[j]) {
			return len(globs[i]) > len(globs[j])
		}
		return globs[i] < globs[j]
	})
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			if patterns[g] == "any" {
				return spec.Param{}, true
			}
			return spec.Param{Kind: patterns[g]}, true
		}
	}
	return declared, false
}

// couldMatch tells whether a service that ignores case could read literal as a
// value of this segment.
func (s segment) couldMatch(literal string) bool {
	re := s.mixed
	if s.param {
		re = regexOf(s.kind)
	}
	c, ok := folded.Load(re)
	if !ok {
		c, _ = folded.LoadOrStore(re, regexp.MustCompile(`(?i)^(?:`+re+`)$`))
	}
	return c.(*regexp.Regexp).MatchString(literal)
}

// folded caches compiled segment patterns: a document compares every public
// path with every private one, and uses only a handful of patterns.
var folded sync.Map
