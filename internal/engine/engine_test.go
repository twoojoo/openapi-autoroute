package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

// fake is a cluster in memory.
type fake struct {
	routes  map[string]gwv1.HTTPRoute
	foreign []gwv1.HTTPRoute
	states  map[string]state.Service
	objects map[string]route.Object // policies, by namespace and ID
	above   []GatewayPolicy
	blind   error // reading policies fails
	writes  int
	fail    error
}

func newFake() *fake {
	return &fake{routes: map[string]gwv1.HTTPRoute{}, states: map[string]state.Service{}, objects: map[string]route.Object{}}
}

func (f *fake) Policies(_ context.Context, ns string) ([]route.Object, error) {
	if f.blind != nil {
		return nil, f.blind
	}
	var out []route.Object
	for _, k := range sortedKeys(f.objects) {
		if f.objects[k].Namespace == ns {
			out = append(out, f.objects[k])
		}
	}
	return out, nil
}
func (f *fake) ApplyPolicy(_ context.Context, o route.Object) (bool, error) {
	if f.fail != nil {
		return false, f.fail
	}
	f.writes++
	f.objects[o.Namespace+"/"+o.ID()] = o
	return false, nil
}
func (f *fake) GatewayPolicies(context.Context) ([]GatewayPolicy, error) { return f.above, nil }
func (f *fake) DeletePolicy(_ context.Context, o route.Object) error {
	f.writes++
	delete(f.objects, o.Namespace+"/"+o.ID())
	return nil
}
func (f *fake) Routes(_ context.Context, ns string) ([]gwv1.HTTPRoute, error) {
	var out []gwv1.HTTPRoute
	for _, k := range sortedKeys(f.routes) {
		if f.routes[k].Namespace == ns {
			out = append(out, f.routes[k])
		}
	}
	return out, nil
}
func (f *fake) ForeignRoutes(context.Context) ([]gwv1.HTTPRoute, error) { return f.foreign, nil }
func (f *fake) Apply(_ context.Context, r gwv1.HTTPRoute) error {
	if f.fail != nil {
		return f.fail
	}
	f.writes++
	f.routes[r.Namespace+"/"+r.Name] = r
	return nil
}
func (f *fake) Delete(_ context.Context, r gwv1.HTTPRoute) error {
	f.writes++
	delete(f.routes, r.Namespace+"/"+r.Name)
	return nil
}
func (f *fake) States(context.Context) (map[string]state.Service, error) {
	out := map[string]state.Service{}
	for k, v := range f.states {
		out[k] = v
	}
	return out, nil
}
func (f *fake) SaveState(_ context.Context, s state.Service) error { f.states[s.Name] = s; return nil }
func (f *fake) DeleteState(_ context.Context, n string) error      { delete(f.states, n); return nil }

func (f *fake) Pods(context.Context, config.Service) (*Pods, error) { return nil, ErrNoCluster }
func (f *fake) EnsureService(context.Context, config.Service, PodVersion) (bool, error) {
	return false, errors.New("unexpected")
}
func (f *fake) VersionServices(context.Context, string) ([]VersionService, error) { return nil, nil }
func (f *fake) DeleteService(context.Context, string, string) error               { return nil }
func (f *fake) OpenGate(context.Context, string, string) error                    { return nil }
func (f *fake) Tell(context.Context, string, string, string) error                { return nil }

func (f *fake) matches() string {
	var out []string
	for _, r := range f.routes {
		for m := range route.Matches(r) {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

type world struct {
	memory *Memory
	t      *testing.T
	f      *fake
	now    time.Time
	docs   map[string]string // service -> document; missing means down
	cfg    *config.Config
}

const base = `
defaults:
  parentRefs: [{name: gw}]
  hostnames: [api.example.com]
  preflight: false
services:
`

func svc(name string, extra ...string) string {
	return fmt.Sprintf("  - {name: %s, namespace: shop, port: 80, spec: {path: /o}%s}\n", name, strings.Join(append([]string{""}, extra...), ", "))
}

func newWorld(t *testing.T, services ...string) *world {
	w := &world{t: t, f: newFake(), now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), docs: map[string]string{}}
	w.config(services...)
	return w
}

func (w *world) config(services ...string) {
	w.t.Helper()
	c, err := config.Parse([]byte(base + strings.Join(services, "")))
	if err != nil {
		w.t.Fatal(err)
	}
	w.cfg = c
}

// doc builds a document: "GET /a" is public, "-GET /a" private.
func doc(ops ...string) string {
	paths := map[string][]string{}
	for _, o := range ops {
		o, private := strings.CutPrefix(o, "-")
		m, p, _ := strings.Cut(o, " ")
		paths[p] = append(paths[p], fmt.Sprintf(`"%s":{"x-autoroute-expose":%v}`, strings.ToLower(m), !private))
	}
	var out []string
	for p, ms := range paths {
		out = append(out, fmt.Sprintf(`"%s":{%s}`, p, strings.Join(ms, ",")))
	}
	return `{"openapi":"3.0.0","paths":{` + strings.Join(out, ",") + `}}`
}

func (w *world) cycle() map[string]Result {
	w.t.Helper()
	if w.memory == nil {
		w.memory = NewMemory()
	}
	e := Engine{Cluster: w.f, Instance: "default", Memory: w.memory, Now: func() time.Time { return w.now },
		Fetch: func(_ context.Context, s config.Service) ([]byte, error) {
			if d, ok := w.docs[s.Name]; ok {
				return []byte(d), nil
			}
			return nil, errors.New("connection refused")
		}}
	rs, err := e.Cycle(context.Background(), w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]Result{}
	for _, r := range rs {
		out[r.Service] = r
	}
	return out
}

func (w *world) want(matches string) {
	w.t.Helper()
	if got := w.f.matches(); got != matches {
		w.t.Fatalf("routes:\n got %s\nwant %s", got, matches)
	}
}

func TestLifecycle(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x", "GET /y", "-GET /z")
	w.cycle()
	w.want("GET /x, GET /y")

	n := w.f.writes
	if r := w.cycle()["a"]; r.Changed || w.f.writes != n {
		t.Fatal("a second cycle must not write anything")
	}

	// New: at once. Gone from the document: after the grace period.
	w.docs["a"] = doc("GET /x", "GET /new")
	if r := w.cycle()["a"]; r.Pending != 1 {
		t.Fatalf("pending %d", r.Pending)
	}
	w.want("GET /new, GET /x, GET /y")
	w.now = w.now.Add(4 * time.Minute)
	w.cycle()
	w.want("GET /new, GET /x, GET /y")
	w.now = w.now.Add(2 * time.Minute)
	w.cycle()
	w.want("GET /new, GET /x")

	// Still documented but private: at once.
	w.docs["a"] = doc("GET /x", "-GET /new")
	w.cycle()
	w.want("GET /x")
}

func TestComingBackStopsTheClock(t *testing.T) {
	w := newWorld(t, svc("a"))
	for i := range 6 {
		w.docs["a"] = doc("GET /x", "GET /y")
		if i%2 == 1 {
			w.docs["a"] = doc("GET /x")
		}
		w.cycle()
		w.want("GET /x, GET /y")
		w.now = w.now.Add(4 * time.Minute)
	}
}

func TestRolloutKeepsPrivatePathsBlocked(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /o/{id}", "-GET /o/export")
	w.cycle()
	before := w.f.matches()
	w.docs["a"] = doc("GET /o/{id}") // old pods still serve /o/export
	w.cycle()
	w.want(before)
	w.now = w.now.Add(6 * time.Minute)
	w.cycle()
	w.want("GET ^/o/[^/]+$")
}

func TestBrokenDocumentKeepsRoutes(t *testing.T) {
	w := newWorld(t, svc("a"), svc("b"))
	w.docs["a"], w.docs["b"] = doc("GET /x"), doc("GET /b")
	w.cycle()
	for _, bad := range []string{"", "<html>", `{"openapi":"3.0.0","paths":{}}`} {
		w.docs["a"] = bad
		w.now = w.now.Add(time.Hour)
		if r := w.cycle(); r["a"].SpecErr == nil || r["b"].SpecErr != nil {
			t.Fatalf("%q: %v", bad, r["a"].SpecErr)
		}
		w.want("GET /b, GET /x")
	}
	delete(w.docs, "a")
	w.docs["b"] = doc("GET /b", "GET /b2")
	w.cycle()
	w.want("GET /b, GET /b2, GET /x") // the other service goes on
}

func TestExcludeWorksWhileTheServiceIsDown(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x", "GET /y")
	w.cycle()
	delete(w.docs, "a")
	w.config(svc("a", "exclude: [/y]"))
	w.cycle()
	w.want("GET /x")
}

func TestRemovalPolicies(t *testing.T) {
	w := newWorld(t, svc("a", "removal: {policy: immediate}"))
	w.docs["a"] = doc("GET /x", "GET /y")
	w.cycle()
	w.docs["a"] = doc("GET /x")
	w.cycle()
	w.want("GET /x")

	w = newWorld(t, svc("a", "removal: {policy: manual}"))
	w.docs["a"] = doc("GET /x", "GET /y")
	w.cycle()
	w.docs["a"] = doc("GET /x")
	w.cycle()
	w.now = w.now.Add(1000 * time.Hour)
	w.cycle()
	w.want("GET /x, GET /y")
	s := w.f.states["a"]
	if got := state.Prune(&s); len(got) != 1 || got[0].Path != "/y" {
		t.Fatalf("pruned %v", got)
	}
	w.f.states["a"] = s
	w.cycle()
	w.want("GET /x")
}

func TestMassRemovalIsHeld(t *testing.T) {
	var all []string
	for i := range 20 {
		all = append(all, fmt.Sprintf("GET /p%02d", i))
	}
	w := newWorld(t, svc("a", "removal: {policy: immediate}"))
	w.docs["a"] = doc(all...)
	w.cycle()
	full := w.f.matches()
	w.docs["a"] = doc(all[:9]...) // 55% gone
	if r := w.cycle()["a"]; !r.Held || r.Pending != 11 {
		t.Fatalf("%+v", r)
	}
	w.want(full)
	w.docs["a"] = doc(all[:10]...) // 50%: allowed
	if r := w.cycle()["a"]; r.Held {
		t.Fatal("held at the limit")
	}
	w.want(strings.Join(all[:10], ", "))
}

func TestServiceLeavesConfiguration(t *testing.T) {
	w := newWorld(t, svc("a"), svc("b"))
	w.docs["a"], w.docs["b"] = doc("GET /x"), doc("GET /b")
	w.cycle()
	w.config(svc("b"))
	if r := w.cycle()["a"]; !r.Removed || r.Pending != 1 {
		t.Fatalf("%+v", r)
	}
	w.want("GET /b, GET /x")
	w.now = w.now.Add(6 * time.Minute)
	w.cycle()
	w.want("GET /b")
	if len(w.f.states) != 1 {
		t.Fatalf("state left behind: %v", w.f.states)
	}
	// Back within the grace period: nothing is removed.
	w.config(svc("a"))
	w.cycle() // b is leaving
	w.config(svc("a"), svc("b"))
	w.cycle()
	w.now = w.now.Add(time.Hour)
	w.cycle()
	w.want("GET /b, GET /x")
}

func TestLostStateIsRebuilt(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x", "GET /y")
	w.cycle()
	clear(w.f.states)
	w.docs["a"] = doc("GET /x")
	w.cycle()
	w.want("GET /x, GET /y")
	w.now = w.now.Add(6 * time.Minute)
	w.cycle()
	w.want("GET /x")
}

func TestFirstServiceWinsAConflict(t *testing.T) {
	w := newWorld(t, svc("a"), svc("b"))
	w.docs["a"], w.docs["b"] = doc("GET /x/{id}"), doc("GET /x/{other}", "POST /x/{id}")
	r := w.cycle()["b"]
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Reason, "service a") {
		t.Fatalf("%v", r.Skipped)
	}
	w.want("GET ^/x/[^/]+$, POST ^/x/[^/]+$")
}

func TestDriftIsRepaired(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x")
	w.cycle()
	for k, r := range w.f.routes {
		c := *r.DeepCopy()
		c.Spec.Hostnames = []gwv1.Hostname{"evil.example.com"}
		w.f.routes[k] = c
	}
	w.cycle()
	for _, r := range w.f.routes {
		if r.Spec.Hostnames[0] != "api.example.com" {
			t.Fatal("not repaired")
		}
	}
}

func TestWiderRouteOfOthers(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /api/x")
	prefix, typ := "/api", gwv1.PathMatchPathPrefix
	foreign := func(service string) gwv1.HTTPRoute {
		return gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "shop"}, Spec: gwv1.HTTPRouteSpec{
			Hostnames: []gwv1.Hostname{"*.example.com"},
			Rules: []gwv1.HTTPRouteRule{{
				Matches:     []gwv1.HTTPRouteMatch{{Path: &gwv1.HTTPPathMatch{Type: &typ, Value: &prefix}}},
				BackendRefs: []gwv1.HTTPBackendRef{{BackendRef: gwv1.BackendRef{BackendObjectReference: gwv1.BackendObjectReference{Name: gwv1.ObjectName(service)}}}},
			}},
		}}
	}
	w.f.foreign = []gwv1.HTTPRoute{foreign("a")}
	if r := w.cycle()["a"]; len(r.Warnings) != 1 {
		t.Fatalf("warnings %v", r.Warnings)
	}
	w.f.foreign = []gwv1.HTTPRoute{foreign("frontend")}
	if r := w.cycle()["a"]; len(r.Warnings) != 0 {
		t.Fatalf("warnings %v", r.Warnings)
	}
}

func TestManyRoutesStayPut(t *testing.T) {
	var all []string
	for i := range 300 {
		all = append(all, fmt.Sprintf("GET /p%03d", i), fmt.Sprintf("POST /p%03d", i))
	}
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc(all...)
	w.cycle()
	where := func() map[string]string {
		out := map[string]string{}
		for k, r := range w.f.routes {
			n := 0
			for _, rule := range r.Spec.Rules {
				n += len(rule.Matches)
				if len(rule.Matches) > 64 {
					t.Fatalf("%d matches in a rule", len(rule.Matches))
				}
			}
			if n > 128 || len(r.Spec.Rules) > 16 {
				t.Fatalf("%s: %d matches, %d rules", k, n, len(r.Spec.Rules))
			}
			for m := range route.Matches(r) {
				out[m] = k
			}
		}
		return out
	}
	before := where()
	if len(before) != 600 || len(w.f.routes) != 5 {
		t.Fatalf("%d matches in %d routes", len(before), len(w.f.routes))
	}
	w.docs["a"] = doc(append(all, "GET /a-first")...)
	n := w.f.writes
	w.cycle()
	after := where()
	if w.f.writes != n+1 {
		t.Fatalf("%d routes rewritten for one new path", w.f.writes-n)
	}
	delete(after, "GET /a-first")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("existing paths moved to another route")
	}
}

func TestObserveWritesNothing(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x")
	e := Engine{Cluster: &ReadOnly{Cluster: w.f}, Instance: "default", Now: time.Now,
		Fetch: func(context.Context, config.Service) ([]byte, error) { return []byte(w.docs["a"]), nil }}
	rs, err := e.Cycle(context.Background(), w.cfg)
	if err != nil || len(rs[0].Added) != 1 || w.f.writes != 0 || len(w.f.states) != 0 {
		t.Fatalf("%v %+v writes %d states %v", err, rs, w.f.writes, w.f.states)
	}
}

func TestFailedApplyDeletesNothing(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("GET /x")
	w.cycle()
	w.f.fail = errors.New("forbidden")
	w.config(strings.Replace(svc("a"), "namespace: shop", "namespace: new", 1))
	if r := w.cycle()["a"]; r.Err == nil {
		t.Fatal("no error")
	}
	w.want("GET /x")
	w.f.fail = nil
	w.cycle()
	w.want("GET /x")
	if len(w.f.routes) != 2 || len(w.f.states["a"].Former) != 1 {
		t.Fatal("the old route must be emptied first")
	}
	w.cycle()
	w.now = w.now.Add(settleDelay)
	w.cycle()
	w.want("GET /x")
	if _, moved := w.f.routes["new/autoroute-a-0"]; !moved || len(w.f.routes) != 1 || len(w.f.states["a"].Former) != 0 {
		t.Fatalf("routes: %v", sortedKeys(w.f.routes))
	}
}

// TestRolloutDoesNotFlap alternates the documents of old and new pods, as a
// load balancer does, and checks that each path changes at most once.
func TestRolloutDoesNotFlap(t *testing.T) {
	old := doc("GET /revoked", "-GET /opened", "GET /same")
	fresh := doc("-GET /revoked", "GET /opened", "GET /same", "GET /new")
	for seed := range 200 {
		rnd := rand.New(rand.NewSource(int64(seed)))
		w := newWorld(t, svc("a"))
		w.docs["a"] = old
		w.cycle()
		w.want("GET /revoked, GET /same")
		w.docs["a"] = fresh
		w.cycle()
		w.want("GET /new, GET /same")
		for range 8 { // four minutes of both
			w.now = w.now.Add(30 * time.Second)
			w.docs["a"] = []string{old, fresh}[rnd.Intn(2)]
			w.cycle()
			w.want("GET /new, GET /same")
		}
		w.docs["a"] = old // one last old pod, then only new ones
		w.cycle()
		w.docs["a"] = fresh
		for range 10 {
			w.now = w.now.Add(30 * time.Second)
			if r := w.cycle()["a"]; len(r.Settling) != 1 {
				t.Fatalf("settling %v", r.Settling)
			}
			w.want("GET /new, GET /same")
		}
		w.now = w.now.Add(30 * time.Second)
		w.cycle()
		w.want("GET /new, GET /opened, GET /same")
		if r := w.cycle()["a"]; r.Changed || len(r.Settling) != 0 {
			t.Fatalf("not at rest: %+v", r)
		}
	}
}

func TestSettleNeedsSeveralReads(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = doc("-GET /x", "GET /y")
	w.cycle()
	w.docs["a"] = doc("GET /x", "GET /y")
	w.cycle()
	w.now = w.now.Add(time.Hour) // the controller was down
	w.cycle()
	w.want("GET /y")
	w.cycle()
	w.want("GET /x, GET /y")
}

func TestConfigurationChangesDoNotWait(t *testing.T) {
	w := newWorld(t, svc("a"))
	w.docs["a"] = `{"openapi":"3.0.0","paths":{"/x":{"get":{}}}}`
	w.cycle()
	w.want("")
	w.config(svc("a", "expose: all"))
	w.cycle()
	w.want("GET /x")
	w.config(svc("a"))
	w.cycle()
	w.want("")
}

func TestParameterFormats(t *testing.T) {
	with := func(format string) string {
		return `{"openapi":"3.0.0","paths":{"/x/{id}":{"get":{"x-autoroute-expose":true,"parameters":[{"name":"id","in":"path","schema":{"type":"` + format + `"}}]}}}}`
	}
	w := newWorld(t, svc("a"))
	w.docs["a"] = with("string")
	w.cycle()
	w.want("GET ^/x/[^/]+$")
	w.docs["a"] = with("integer") // narrower: at once
	w.cycle()
	w.want("GET ^/x/-?[0-9]+$")
	w.docs["a"] = with("string") // wider: later
	for range 10 {
		w.cycle()
		w.want("GET ^/x/-?[0-9]+$")
		w.now = w.now.Add(30 * time.Second)
	}
	w.cycle()
	w.want("GET ^/x/[^/]+$")
}

func TestDenyPrefixes(t *testing.T) {
	deny := svc("a", "denyPrefixes: [/api]")
	w := newWorld(t, deny)
	w.docs["a"] = doc("GET /api/x")
	w.cycle()
	w.want("404 /api, GET /api/x")
	if r := w.cycle()["a"]; r.Changed {
		t.Fatal("a second cycle must not write anything")
	}
	r := w.f.routes["shop/autoroute-a-deny"]
	if len(r.Spec.Rules[0].BackendRefs) != 0 || r.Spec.Rules[0].Filters[0].ExtensionRef.Name != "autoroute-a-deny" {
		t.Fatalf("%+v", r.Spec)
	}

	// Refused, for example without its filter: written again.
	r.Status.Parents = []gwv1.RouteParentStatus{{Conditions: []metav1.Condition{{Type: "ResolvedRefs", Status: "False"}}}}
	w.f.routes["shop/autoroute-a-deny"] = r
	if res := w.cycle()["a"]; !res.Changed || len(res.Rejected) != 1 {
		t.Fatalf("%+v", res)
	}

	prefix := "/api/"
	w.f.foreign = []gwv1.HTTPRoute{{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "x"}, Spec: gwv1.HTTPRouteSpec{
		Rules: []gwv1.HTTPRouteRule{{Matches: []gwv1.HTTPRouteMatch{{Path: &gwv1.HTTPPathMatch{Value: &prefix}}}}}}}}
	if res := w.cycle()["a"]; len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "older of the two") {
		t.Fatalf("%v", res.Warnings)
	}

	w.config(svc("a"))
	w.cycle()
	w.want("GET /api/x")
	w.config(deny)
	w.cycle()
	w.config(svc("b"))
	w.docs["b"] = doc("GET /b")
	w.cycle()
	w.now = w.now.Add(time.Hour)
	w.cycle()
	w.want("GET /b")
}

func TestTimeouts(t *testing.T) {
	w := newWorld(t, svc("a", "timeouts: {request: 90s}", "extraPaths: [{value: /live, timeouts: {request: 0s}}, {value: /ws}]", "denyPrefixes: [/]"))
	w.docs["a"] = doc("GET /x")
	w.cycle()
	got := map[string]string{}
	for _, r := range w.f.routes {
		for _, rule := range r.Spec.Rules {
			limit := "gateway"
			if rule.Timeouts != nil {
				limit = string(*rule.Timeouts.Request)
			}
			for _, m := range rule.Matches {
				got[*m.Path.Value] = limit
			}
		}
	}
	want := map[string]string{"/x": "90s", "/ws": "90s", "/live": "0s", "/": "gateway"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	w.config(svc("a"))
	w.cycle()
	for _, r := range w.f.routes {
		if r.Spec.Rules[0].Timeouts != nil {
			t.Fatal("the timeout stayed")
		}
	}
}
