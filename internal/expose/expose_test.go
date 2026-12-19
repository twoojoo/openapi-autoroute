package expose

import (
	"fmt"
	"math/rand"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

func op(public bool, method, path string, params ...string) Operation {
	o := Operation{Operation: spec.Operation{Method: method, Path: path, Params: map[string]spec.Param{}}, Public: public}
	for _, p := range params {
		name, kind, _ := strings.Cut(p, "=")
		if v, ok := strings.CutPrefix(kind, "enum:"); ok {
			o.Params[name] = spec.Param{Kind: "enum", Enum: strings.Split(v, ",")}
		} else {
			o.Params[name] = spec.Param{Kind: kind}
		}
	}
	return o
}

var cache = map[string]*regexp.Regexp{}

func compiled(s string) *regexp.Regexp {
	if cache[s] == nil {
		cache[s] = regexp.MustCompile(s)
	}
	return cache[s]
}

func passes(eps []Endpoint, method, path string) bool {
	for _, e := range eps {
		if e.Method != method {
			continue
		}
		if e.Type == Exact && e.Value == path || e.Type == Regex && compiled(e.Value).MatchString(path) {
			return true
		}
	}
	return false
}

func TestBuild(t *testing.T) {
	const id = "3f2b8a10-1111-4222-8333-444455556666"
	tests := []struct {
		name    string
		ops     []Operation
		opt     Options
		yes, no []string // "METHOD /path"
		skipped int
	}{
		{
			name: "only public operations, per method",
			ops:  []Operation{op(true, "GET", "/orders"), op(false, "POST", "/orders")},
			yes:  []string{"GET /orders"},
			no:   []string{"POST /orders", "GET /orders/", "GET /orders/1", "GET /other"},
		},
		{
			name: "a private path under a public parameter stays private",
			ops:  []Operation{op(true, "GET", "/orders/{id}"), op(false, "GET", "/orders/export")},
			yes:  []string{"GET /orders/1", "GET /orders/expor", "GET /orders/exports", "GET /orders/e", "GET /orders/xexport"},
			no: []string{"GET /orders/export", "GET /orders/Export", "GET /orders/EXPORT", "GET /orders/%65xport",
				"GET /orders/export;a=1", "GET /orders/export.json", "GET /orders/", "GET /orders/1/2"},
		},
		{
			name: "words sharing a prefix",
			ops: []Operation{op(true, "GET", "/a/{id}"), op(false, "GET", "/a/export"), op(false, "GET", "/a/export-all"),
				op(false, "GET", "/a/ex"), op(false, "GET", "/a/me")},
			yes: []string{"GET /a/exp", "GET /a/export-al", "GET /a/export-", "GET /a/m", "GET /a/men", "GET /a/z"},
			no:  []string{"GET /a/export", "GET /a/export-all", "GET /a/ex", "GET /a/me", "GET /a/ME"},
		},
		{
			name: "another method does not matter",
			ops:  []Operation{op(true, "GET", "/orders/{id}"), op(false, "POST", "/orders/export")},
			yes:  []string{"GET /orders/export"},
			no:   []string{"POST /orders/export", "POST /orders/1"},
		},
		{
			name: "a public path under a public parameter needs no care",
			ops:  []Operation{op(true, "GET", "/orders/{id}"), op(true, "GET", "/orders/mine")},
			yes:  []string{"GET /orders/mine", "GET /orders/7"},
		},
		{
			name: "a format makes the two disjoint",
			ops:  []Operation{op(true, "GET", "/orders/{id}", "id=uuid"), op(false, "GET", "/orders/export")},
			yes:  []string{"GET /orders/" + id},
			no:   []string{"GET /orders/export", "GET /orders/1"},
		},
		{
			name: "paramPatterns give the format the document lacks",
			ops:  []Operation{op(true, "GET", "/orders/{orderId}")},
			opt:  Options{ParamPatterns: map[string]string{"*Id": "uuid", "*": "any"}},
			yes:  []string{"GET /orders/" + id},
			no:   []string{"GET /orders/1"},
		},
		{
			name: "enum loses the private value",
			ops:  []Operation{op(true, "GET", "/r/{k}", "k=enum:day,week,raw"), op(false, "GET", "/r/raw")},
			yes:  []string{"GET /r/day", "GET /r/week"},
			no:   []string{"GET /r/raw", "GET /r/month"},
		},
		{
			name:    "integer parameter against a private number cannot be expressed",
			ops:     []Operation{op(true, "GET", "/y/{y}", "y=integer"), op(false, "GET", "/y/2020")},
			no:      []string{"GET /y/2020", "GET /y/2021"},
			skipped: 1,
		},
		{
			name:    "same shape as a private path",
			ops:     []Operation{op(true, "GET", "/a/{id}"), op(false, "GET", "/a/{name}")},
			no:      []string{"GET /a/1"},
			skipped: 1,
		},
		{
			name:    "private path overlapping on two parameters",
			ops:     []Operation{op(true, "GET", "/{a}/{b}"), op(false, "GET", "/x/y")},
			no:      []string{"GET /x/y", "GET /1/2"},
			skipped: 1,
		},
		{
			name: "more specific than a private template",
			ops:  []Operation{op(true, "GET", "/a/{id}/items"), op(false, "GET", "/a/{id}/{other}")},
			yes:  []string{"GET /a/1/items"},
			no:   []string{"GET /a/1/secret"},
		},
		{
			name: "private template crossing a public one",
			ops:  []Operation{op(true, "GET", "/a/{x}/c"), op(false, "GET", "/a/b/{y}")},
			yes:  []string{"GET /a/1/c"},
			no:   []string{"GET /a/b/c", "GET /a/b/1"},
		},
		{
			name: "exclude wins and also covers undocumented paths",
			ops:  []Operation{op(true, "GET", "/internal/x"), op(true, "GET", "/orders/{id}"), op(true, "GET", "/{tenant}/info")},
			opt:  Options{Exclude: []string{"/internal/**", "/orders/debug", "/*/x"}},
			yes:  []string{"GET /orders/1", "GET /acme/info"},
			no:   []string{"GET /internal/x", "GET /orders/debug", "GET /internal/info"},
		},
		{
			name: "text around a parameter",
			ops:  []Operation{op(true, "GET", "/files/{name}.csv"), op(false, "GET", "/files/list")},
			yes:  []string{"GET /files/a.csv"},
			no:   []string{"GET /files/list", "GET /files/a.txt", "GET /files/axcsv"},
		},
		{
			name:    "text around a parameter against a private match",
			ops:     []Operation{op(true, "GET", "/files/{name}.csv"), op(false, "GET", "/files/secret.csv")},
			no:      []string{"GET /files/secret.csv", "GET /files/a.csv"},
			skipped: 1,
		},
		{
			name: "greedy parameters are not supported, public or private",
			ops: []Operation{op(true, "GET", "/p/{rest*}"), op(false, "GET", "/q/secret/{rest*}"),
				op(true, "GET", "/q/{a}/{b}")},
			yes:     []string{"GET /q/1/2"},
			no:      []string{"GET /p/1", "GET /q/secret/2"},
			skipped: 1,
		},
		{
			name: "regex characters are literals",
			ops:  []Operation{op(true, "GET", "/v1.0/{id}")},
			yes:  []string{"GET /v1.0/1"},
			no:   []string{"GET /v1x0/1"},
		},
		{
			name: "strict wants a format for every parameter",
			ops: []Operation{op(true, "GET", "/a"), op(true, "GET", "/b/{id}", "id=uuid"), op(true, "GET", "/c/{name}"),
				op(true, "GET", "/d/{x}.csv"), op(true, "GET", "/e/{slug}"), op(false, "GET", "/f/{x}")},
			opt:     Options{Strict: true, ParamPatterns: map[string]string{"slug": "any"}},
			yes:     []string{"GET /a", "GET /b/" + id, "GET /e/anything"},
			no:      []string{"GET /c/1", "GET /d/1.csv"},
			skipped: 2,
		},
		{
			name: "preflight follows the path, unless the document has its own",
			ops: []Operation{op(true, "POST", "/a"), op(false, "POST", "/b"), op(true, "POST", "/c"),
				op(false, "OPTIONS", "/c")},
			opt: Options{Preflight: true},
			yes: []string{"POST /a", "OPTIONS /a", "POST /c"},
			no:  []string{"OPTIONS /b", "OPTIONS /c"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eps, skipped := Build(tt.ops, tt.opt)
			if len(skipped) != tt.skipped {
				t.Errorf("skipped = %v, want %d", skipped, tt.skipped)
			}
			for _, r := range tt.yes {
				m, p, _ := strings.Cut(r, " ")
				if !passes(eps, m, p) {
					t.Errorf("%s should pass: %v", r, eps)
				}
			}
			for _, r := range tt.no {
				m, p, _ := strings.Cut(r, " ")
				if passes(eps, m, p) {
					t.Errorf("%s should not pass: %v", r, eps)
				}
			}
		})
	}
}

func TestTooManyWordsIsSkippedNotWidened(t *testing.T) {
	ops := []Operation{op(true, "GET", "/a/{id}")}
	for i := range 60 {
		ops = append(ops, op(false, "GET", fmt.Sprintf("/a/%c%c%d-private", 'a'+i%26, 'a'+i/26, i)))
	}
	eps, skipped := Build(ops, Options{})
	if len(eps) != 0 || len(skipped) != 1 {
		t.Fatalf("eps %v, skipped %v", eps, skipped)
	}
}

// service is an independent model of what runs behind the gateway: it decodes
// the path, ignores case and prefers literal segments, like common routers.
func service(ops []Operation, method, path string, stripExt bool) *Operation {
	var segs []string
	for _, s := range strings.Split(path[1:], "/") {
		s, _, _ = strings.Cut(s, ";")
		if d, err := url.PathUnescape(s); err == nil {
			s = d
		}
		if stripExt {
			s, _, _ = strings.Cut(s, ".")
		}
		segs = append(segs, strings.ToLower(s))
	}
	var best *Operation
	bestRank := ""
	for i, o := range ops {
		t := strings.Split(o.Path[1:], "/")
		if o.Method != method || len(t) != len(segs) {
			continue
		}
		rank, ok := "", true
		for j, s := range t {
			if strings.HasPrefix(s, "{") {
				rank += "0"
				ok = ok && segs[j] != ""
			} else {
				rank += "1"
				ok = ok && s == segs[j]
			}
		}
		// On equal rank a private operation wins: assume the worst.
		if ok && (best == nil || rank > bestRank || rank == bestRank && !o.Public) {
			best, bestRank = &ops[i], rank
		}
	}
	return best
}

// TestNothingPrivatePasses checks random APIs against random requests,
// including the usual ways around a path filter.
func TestNothingPrivatePasses(t *testing.T) {
	words := []string{"a", "ab", "abc", "export", "export-all", "ex", "me", "s", "k-9"}
	rounds := 4000
	if testing.Short() {
		rounds = 500
	}
	allowed, denied, published := 0, 0, 0
	for seed := range rounds {
		r := rand.New(rand.NewSource(int64(seed)))
		var ops []Operation
		seen := map[string]bool{}
		for range 2 + r.Intn(9) {
			path := ""
			for j := range 1 + r.Intn(3) {
				if r.Intn(2) == 0 {
					path += fmt.Sprintf("/{p%d}", j)
				} else {
					path += "/" + words[r.Intn(len(words))]
				}
			}
			if seen[path] {
				continue
			}
			seen[path] = true
			ops = append(ops, op(r.Intn(2) == 0, "GET", path))
		}
		clear(cache)
		eps, skipped := Build(ops, Options{})
		published += len(eps)
		missing := map[string]bool{}
		for _, s := range skipped {
			missing[s.Template] = true
		}
		for range 60 {
			path, plain := "", true
			for range 1 + r.Intn(3) {
				s := words[r.Intn(len(words))]
				switch r.Intn(9) {
				case 0:
					s, plain = strings.ToUpper(s), false
				case 1:
					s, plain = fmt.Sprintf("%%%02x%s", s[0], s[1:]), false
				case 2:
					s, plain = s+";x=1", false
				case 3:
					s, plain = s+".json", false
				case 4:
					s = fmt.Sprint(r.Intn(1000))
				case 5:
					s += "x"
				}
				path += "/" + s
			}
			got := passes(eps, "GET", path)
			for _, ext := range []bool{false, true} {
				if o := service(ops, "GET", path, ext); got && o != nil && !o.Public {
					t.Fatalf("seed %d: %s reaches private %s\nops: %v\nroutes: %v", seed, path, o.Path, ops, eps)
				}
			}
			if got {
				allowed++
			} else {
				denied++
			}
			// The other way round: a plain request that only public operations
			// could serve must get through.
			if o := service(ops, "GET", path, false); plain && o != nil && o.Public && !got && !missing[o.Path] && !touchesPrivate(ops, path) {
				t.Fatalf("seed %d: %s is public (%s) but blocked\nops: %v\nroutes: %v", seed, path, o.Path, ops, eps)
			}
		}
	}
	if allowed < 1000 || denied < 1000 || published < 1000 {
		t.Fatalf("the test proves little: %d allowed, %d denied, %d published", allowed, denied, published)
	}
}

func touchesPrivate(ops []Operation, path string) bool {
	for _, o := range ops {
		if !o.Public && service([]Operation{o}, "GET", path, false) != nil {
			return true
		}
	}
	return false
}

func FuzzNotWords(f *testing.F) {
	f.Add("export", "ex", "export")
	f.Add("a.b", "a", "A.B")
	f.Add("[x]", "^-", "[X]")
	f.Fuzz(func(t *testing.T, a, b, s string) {
		for _, w := range []string{a, b} {
			if w == "" || len(w) > 40 || !literalRe.MatchString(w) || strings.ContainsAny(w, "%;") {
				t.Skip()
			}
		}
		if !literalRe.MatchString(s) {
			t.Skip()
		}
		got := regexp.MustCompile("^" + notWords([]string{a, b}) + "$").MatchString(s)
		l := strings.ToLower(s)
		blocked := s == "" || strings.ContainsAny(s, "%;")
		for _, w := range []string{strings.ToLower(a), strings.ToLower(b)} {
			blocked = blocked || l == w || strings.HasPrefix(l, w+".")
		}
		if got == blocked {
			t.Fatalf("words %q %q, segment %q: match %v", a, b, s, got)
		}
	})
}

// guarded gives operations a policy: "!" in front of the path wants a token.
func guarded(paths ...string) []Operation {
	var out []Operation
	for _, p := range paths {
		p, locked := strings.CutPrefix(p, "!")
		o := op(true, "GET", p)
		if locked {
			o.Policy.Auth = "token"
		}
		out = append(out, o)
	}
	return out
}

func tighter(a, b string) bool { return a == b || b == "" }

func TestPoliciesAreKeptApart(t *testing.T) {
	number := guarded("/y/{y}", "!/y/2020")
	number[0].Params = map[string]spec.Param{"y": {Kind: "integer"}}
	opposite := guarded("!/y/{y}", "/y/2020")
	opposite[0].Params = map[string]spec.Param{"y": {Kind: "integer"}}
	limits := guarded("/a/{x}", "/a/b")
	limits[1].Policy.Limit = "few"
	for _, tt := range []struct {
		name    string
		ops     []Operation
		opt     Options
		yes, no []string // on the routes without a token
		skipped int
	}{
		{"a word", guarded("/o/{id}", "!/o/export"), Options{}, []string{"/o/1"}, []string{"/o/export", "/o/Export", "/o/%65xport", "/o/export.json"}, 0},
		{"impossible to carve out", number, Options{}, nil, []string{"/y/2020", "/y/2021"}, 1},
		{"the other way round nothing is at stake", opposite, Options{}, []string{"/y/2020"}, []string{"/y/2021"}, 0},
		{"another version", guarded("/o/{id}"), Options{Public: guarded("!/o/export")}, []string{"/o/1"}, []string{"/o/Export"}, 0},
		{"a rule", guarded("/{x}/list"), Options{Fences: []Fence{{Path: "/admin/**"}}}, []string{"/b/list"}, []string{"/admin/list", "/Admin/list"}, 0},
		{"templates that cross", guarded("/b/{x}", "!/{y}/c"), Options{}, []string{"/b/1"}, []string{"/b/c", "/x/c"}, 0},
		{"limits", limits, Options{}, []string{"/a/1", "/a/b"}, []string{"/a/B"}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.opt.Tighter = tighter
			eps, skipped := Build(tt.ops, tt.opt)
			if len(skipped) != tt.skipped {
				t.Errorf("skipped %v", skipped)
			}
			var open []Endpoint
			for _, e := range eps {
				if e.Policy.Auth == "" {
					open = append(open, e)
				}
			}
			for _, p := range tt.yes {
				if !passes(open, "GET", p) {
					t.Errorf("%s should pass: %v", p, open)
				}
			}
			for _, p := range tt.no {
				if passes(open, "GET", p) {
					t.Errorf("%s should not pass: %v", p, open)
				}
			}
		})
	}
}

// TestNoWayAroundAPolicy is TestNothingPrivatePasses for public operations: no
// request may reach one that wants a token through a route that does not ask.
func TestNoWayAroundAPolicy(t *testing.T) {
	words := []string{"a", "ab", "export", "export-all", "ex", "me"}
	rounds := 4000
	if testing.Short() {
		rounds = 500
	}
	allowed := 0
	for seed := range rounds {
		r := rand.New(rand.NewSource(int64(seed)))
		var paths []string
		seen := map[string]bool{}
		for range 2 + r.Intn(9) {
			path := ""
			for j := range 1 + r.Intn(3) {
				if r.Intn(2) == 0 {
					path += fmt.Sprintf("/{p%d}", j)
				} else {
					path += "/" + words[r.Intn(len(words))]
				}
			}
			if !seen[path] {
				seen[path] = true
				paths = append(paths, []string{"", "!"}[r.Intn(2)]+path)
			}
		}
		ops := guarded(paths...)
		clear(cache)
		eps, skipped := Build(ops, Options{Tighter: tighter})
		missing := map[string]bool{}
		for _, s := range skipped {
			missing[s.Template] = true
		}
		var open []Endpoint
		for _, e := range eps {
			if e.Policy.Auth == "" {
				open = append(open, e)
			}
		}
		// On equal rank the model must assume the worst.
		worst := make([]Operation, len(ops))
		for i, o := range ops {
			worst[i] = o
			worst[i].Public = o.Policy.Auth == ""
		}
		for range 60 {
			path, plain := "", true
			for range 1 + r.Intn(3) {
				s := words[r.Intn(len(words))]
				switch r.Intn(7) {
				case 0:
					s, plain = strings.ToUpper(s), false
				case 1:
					s, plain = fmt.Sprintf("%%%02x%s", s[0], s[1:]), false
				case 2:
					s, plain = s+";x=1", false
				case 3:
					s, plain = s+".json", false
				case 4:
					s = fmt.Sprint(r.Intn(1000))
				}
				path += "/" + s
			}
			// And nothing is lost: some route takes what the service has.
			if o := service(worst, "GET", path, false); plain && o != nil && !missing[o.Path] && !passes(eps, "GET", path) {
				t.Fatalf("seed %d: nobody takes %s, of %s\nops: %v\nroutes: %v", seed, path, o.Path, paths, eps)
			}
			if !passes(open, "GET", path) {
				continue
			}
			allowed++
			for _, ext := range []bool{false, true} {
				if o := service(worst, "GET", path, ext); o != nil && !o.Public {
					t.Fatalf("seed %d: %s reaches %s without a token\nops: %v\nroutes: %v", seed, path, o.Path, paths, open)
				}
			}
		}
	}
	if allowed < rounds {
		t.Fatalf("the test proves little: %d requests allowed", allowed)
	}
}
