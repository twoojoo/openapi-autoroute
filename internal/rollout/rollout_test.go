package rollout

import (
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// ops reads "/a -/b /c/{id=uuid}": a dash means private.
func ops(s string) []expose.Operation {
	var out []expose.Operation
	for _, p := range strings.Fields(s) {
		p, private := strings.CutPrefix(p, "-")
		o := expose.Operation{Operation: spec.Operation{Method: "GET", Params: map[string]spec.Param{}}, Public: !private}
		o.Path = regexp.MustCompile(`\{(\w+)=(\w+)\}`).ReplaceAllStringFunc(p, func(m string) string {
			name, kind, _ := strings.Cut(m[1:len(m)-1], "=")
			o.Params[name] = spec.Param{Kind: kind}
			return "{" + name + "}"
		})
		out = append(out, o)
	}
	return out
}

func show(ps []Placed) string {
	var out []string
	for _, p := range ps {
		v := p.Value
		if p.Type == expose.Regex {
			v = p.Template + "~" + v
		}
		if len(p.Versions) > 0 {
			v += "@" + strings.Join(p.Versions, "+")
		}
		out = append(out, v)
	}
	return strings.Join(out, " ")
}

func TestCases(t *testing.T) {
	v := func(id string, ph Phase, s string) Version { return Version{id, ph, ops(s)} }
	const uuid = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`
	for _, tt := range []struct {
		name string
		vs   []Version // the target is the last one
		want string
	}{
		{"one version", []Version{v("a", Active, "/x -/y")}, "/x"},
		{"nothing runs", []Version{v("a", Starting, "/x")}, ""},

		{"new, starting", []Version{v("a", Active, "/x"), v("b", Starting, "/x /new")}, "/x"},
		{"new, active", []Version{v("a", Active, "/x"), v("b", Active, "/x /new")}, "/new@b /x"},
		{"new, alone", []Version{v("a", Leaving, "/x"), v("b", Active, "/x /new")}, "/new@b /x"},

		{"new, all gone but it", []Version{v("b", Active, "/x /new")}, "/new /x"},

		{"removed, starting", []Version{v("a", Active, "/x /old"), v("b", Starting, "/x")}, "/old@a /x"},
		{"removed, active", []Version{v("a", Active, "/x /old"), v("b", Active, "/x")}, "/old@a /x"},
		{"removed, alone", []Version{v("a", Leaving, "/x /old"), v("b", Active, "/x")}, "/x"},

		{"revoked, starting", []Version{v("a", Active, "/x"), v("b", Starting, "-/x")}, "/x@a"},
		{"revoked, active", []Version{v("a", Active, "/x"), v("b", Active, "-/x")}, ""},
		{"opened, starting", []Version{v("a", Active, "-/x"), v("b", Starting, "/x")}, ""},
		{"opened, active", []Version{v("a", Active, "-/x"), v("b", Active, "/x")}, "/x@b"},

		{"private under a parameter, starting", []Version{v("a", Active, "/o/{id}"), v("b", Starting, "/o/{id} -/o/e")},
			`/o/{id}~^/o/(?i:(?:[^/%;e][^/%;]*|e[^/%;.][^/%;]*))$`},
		{"private in the old version only, leaving", []Version{v("a", Leaving, "/o/{id} -/o/e"), v("b", Active, "/o/{id}")},
			`/o/{id}~^/o/(?i:(?:[^/%;e][^/%;]*|e[^/%;.][^/%;]*))$`},
		{"renamed parameter", []Version{v("a", Active, "/o/{id}"), v("b", Active, "/o/{order}")}, `/o/{order}~^/o/[^/]+$`},

		{"wider format", []Version{v("a", Active, "/o/{id=uuid}"), v("b", Active, "/o/{id}")},
			"/o/{id}~^/o/" + uuid + `$ /o/{id}~^/o/[^/]+$@b`},
		{"narrower format", []Version{v("a", Active, "/o/{id}"), v("b", Active, "/o/{id=uuid}")},
			"/o/{id}~^/o/" + uuid + `$ /o/{id}~^/o/[^/]+$@a`},
		{"unrelated formats", []Version{v("a", Active, "/o/{id=date}"), v("b", Active, "/o/{id=integer}")},
			`/o/{id}~^/o/-?[0-9]+$@b /o/{id}~^/o/[0-9]{4}-[0-9]{2}-[0-9]{2}$@a`},

		{"impossible to carve out everywhere", []Version{v("a", Active, "-/{x}/{y} /{x}/b"), v("b", Active, "/{x}/{y} /{x}/b")},
			`/{x}/b~^/[^/]+/b$ /{x}/{y}~^/[^/]+/[^/]+$@b`},
		{"three versions", []Version{v("a", Active, "/x /1"), v("b", Active, "/x /1 /2"), v("c", Active, "/x /2 /3")},
			"/1@a+b /2@b+c /3@c /x"},
		{"rollback", []Version{v("b", Active, "/x /new"), v("a", Active, "/x /old")}, "/new@b /old@a /x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, skipped := Compute(Input{Versions: tt.vs, Target: tt.vs[len(tt.vs)-1].ID})
			if show(got) != tt.want || len(skipped) > 0 {
				t.Errorf("\n got %s\nwant %s\nskipped %v", show(got), tt.want, skipped)
			}
		})
	}
	vs := []Version{v("a", Active, "/x /o/old /o/{id}"), v("b", Active, "/x /o/{id}")}
	got, _ := Compute(Input{Versions: vs, Target: "b", Immediate: true})
	if s := show(got); strings.Contains(s, "/o/old") || regexp.MustCompile(got[0].Value).MatchString("/o/old") {
		t.Errorf("immediate: %s", s)
	}
	got, _ = Compute(Input{Versions: vs, Target: "b", Lingering: ops("/gone -/o/secret")})
	if s := show(got); !strings.HasPrefix(s, "/gone ") || regexp.MustCompile(got[1].Value).MatchString("/o/secret") && got[1].Type == expose.Regex {
		t.Errorf("lingering: %s", s)
	}
}

// serve is what a pod does: literal segments win over parameters.
func serve(os []expose.Operation, path string) *expose.Operation {
	segs := strings.Split(path, "/")
	var best *expose.Operation
	rank := ""
	for i, o := range os {
		t := strings.Split(o.Path, "/")
		if len(t) != len(segs) {
			continue
		}
		r, ok := "", true
		for j := range t {
			if strings.HasPrefix(t[j], "{") {
				r += "0"
			} else {
				r += "1"
				ok = ok && strings.EqualFold(t[j], segs[j])
			}
		}
		if ok && (best == nil || r > rank) {
			best, rank = &os[i], r
		}
	}
	return best
}

// TestRandomVersions checks placements against an independent model of a
// gateway and of pods: whatever rule the gateway picks, the request must land
// on a version that has the operation and makes it public.
func TestRandomVersions(t *testing.T) {
	words := []string{"a", "ab", "b", "c"}
	pinned, shared := 0, 0
	rounds, enough := 12000, 1000
	if testing.Short() {
		rounds, enough = 2000, 300
	}
	for seed := range rounds {
		r := rand.New(rand.NewSource(int64(seed)))
		path := func() string {
			p := ""
			for j := range 1 + r.Intn(2) {
				if r.Intn(2) == 0 {
					p += fmt.Sprintf("/{p%d}", j)
				} else {
					p += "/" + words[r.Intn(len(words))]
				}
			}
			return p
		}
		base := map[string]bool{}
		for range 2 + r.Intn(5) {
			base[path()] = r.Intn(3) > 0
		}
		var in Input
		for i := range 1 + r.Intn(3) {
			for p := range base { // each version changes a little
				switch r.Intn(8) {
				case 0:
					delete(base, p)
				case 1:
					base[p] = !base[p]
				}
			}
			if r.Intn(2) == 0 {
				base[path()] = r.Intn(3) > 0
			}
			v := Version{ID: fmt.Sprint(i), Phase: Phase(r.Intn(3))}
			for p, public := range base {
				v.Ops = append(v.Ops, expose.Operation{Operation: spec.Operation{Method: "GET", Path: p}, Public: public})
			}
			slices.SortFunc(v.Ops, func(a, b expose.Operation) int { return strings.Compare(a.Path, b.Path) })
			in.Versions = append(in.Versions, v)
			in.Target = v.ID
		}
		got, skipped := Compute(in)
		missing := map[string]bool{}
		for _, s := range skipped {
			missing[expose.Shape(s.Template)] = true
		}
		res := make([]*regexp.Regexp, len(got))
		for i, e := range got {
			if e.Type == expose.Regex {
				res[i] = regexp.MustCompile(e.Value)
			}
			if len(e.Versions) > 0 {
				pinned++
			} else {
				shared++
			}
		}
		for range 25 {
			req := ""
			for range 1 + r.Intn(2) {
				req += "/" + append(words, "zz", "A")[r.Intn(6)]
			}
			hits := 0
			for _, exact := range []bool{true, false} {
				for i, e := range got {
					if hits > 0 && !exact && e.Type == expose.Regex && slices.ContainsFunc(got, func(g Placed) bool { return g.Type == expose.Exact && g.Value == req }) {
						continue // the gateway prefers the exact match
					}
					if (e.Type == expose.Exact) != exact || exact && e.Value != req || !exact && !res[i].MatchString(req) {
						continue
					}
					hits++
					for _, v := range in.Versions {
						if v.Phase != Active && len(e.Versions) > 0 {
							continue
						}
						if len(e.Versions) > 0 && !slices.Contains(e.Versions, v.ID) {
							continue
						}
						o := serve(v.Ops, req)
						if o != nil && !o.Public {
							t.Fatalf("seed %d: %s reaches private %s on version %s (%+v)\n%s\nin %+v", seed, req, o.Path, v.ID, v.Phase, show(got), in)
						}
						if v.Phase == Active && o == nil {
							t.Fatalf("seed %d: %s goes to version %s, which lacks it\n%s\nin %+v", seed, req, v.ID, show(got), in)
						}
					}
				}
			}
			// A path every present version serves publicly must be routed,
			// unless it could not be published at all.
			all, active := true, false
			for _, v := range in.Versions {
				o := serve(v.Ops, req)
				for _, p := range v.Ops { // ambiguous paths may stay closed
					all = all && (p.Public || serve([]expose.Operation{p}, req) == nil)
				}
				active = active || v.Phase == Active
				all = all && o != nil && o.Public && !missing[expose.Shape(o.Path)] && req == strings.ToLower(req)
			}
			if all && active && hits == 0 {
				t.Fatalf("seed %d: %s is public everywhere but not routed\n%s\nskipped %v\nin %+v", seed, req, show(got), skipped, in)
			}
		}
	}
	if pinned < enough || shared < enough {
		t.Fatalf("the test proves little: %d pinned, %d shared", pinned, shared)
	}
}
