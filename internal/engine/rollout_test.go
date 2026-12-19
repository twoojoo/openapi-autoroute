package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/rollout"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// tick is the time between two cycles of the simulation.
const tick = 500 * time.Millisecond

type pod struct {
	name, version   string
	running, ready  bool
	served          bool // has been ready
	gated, deleting bool
}

// sim is a cluster with a Deployment being updated and a gateway that takes
// routes in with a delay.
type sim struct {
	*fake
	t        *testing.T
	now      time.Time
	gate     bool // the pods have a readiness gate
	late     bool // the service still sends requests to pods shutting down
	pods     []*pod
	versions map[string]map[string]bool // version -> path -> public
	broken   map[string]bool
	target   string
	services map[string]string // name -> version
	taken    map[string]gwv1.HTTPRoute
	age      map[string]int
	told     []string
	cfg      *config.Config
	memory   *Memory
	n        int
	rnd      *rand.Rand
	last     Result

	auths  map[string]map[string]string // version -> path -> security
	armed  map[string]route.Object      // policies the gateway has taken in
	refuse string                       // the kind of policy it does not accept
	winner string                       // the route hit chose
	hasty  [][2]string                  // deleted too early: route and endpoint
	whole  string                       // the document, when versions are not visible
}

func newSim(t *testing.T, gate bool, extra ...string) *sim {
	s := &sim{fake: newFake(), t: t, gate: gate, now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		versions: map[string]map[string]bool{}, broken: map[string]bool{}, services: map[string]string{},
		taken: map[string]gwv1.HTTPRoute{}, age: map[string]int{}, memory: NewMemory()}
	if gate {
		extra = append(extra, "rollout: {readinessGate: true}")
	}
	c, err := config.Parse([]byte(base + svc("a", extra...)))
	if err != nil {
		t.Fatal(err)
	}
	s.cfg = c
	return s
}

func (s *sim) Apply(ctx context.Context, r gwv1.HTTPRoute) error {
	k := r.Namespace + "/" + r.Name
	old := s.routes[k]
	r.Generation, r.Status = old.Generation+1, old.Status
	if _, ok := s.age[k]; !ok {
		s.n++
		s.age[k] = s.n
	}
	return s.fake.Apply(ctx, r)
}

func (s *sim) Delete(ctx context.Context, r gwv1.HTTPRoute) error {
	k := r.Namespace + "/" + r.Name
	for _, h := range route.Holds(s.taken[k]) {
		for other, o := range s.taken {
			if other != k && slices.Contains(route.Holds(o), h) && slices.Contains(route.Holds(s.routes[other]), h) {
				s.hasty = append(s.hasty, [2]string{k, h}) // unless the other goes too
			}
		}
	}
	delete(s.age, k)
	return s.fake.Delete(ctx, r)
}

// sync is the gateway taking in the routes.
func (s *sim) sync() {
	s.taken = map[string]gwv1.HTTPRoute{}
	for k := range s.routes {
		s.take(k)
	}
	s.judge()
}

// judge is the gateway taking in the policies that some route uses.
func (s *sim) judge() {
	s.armed = map[string]route.Object{}
	for k, o := range s.objects {
		s.armed[k] = o // known, for any route that comes
		used := false
		for _, r := range s.taken {
			used = used || o.Used(r)
		}
		if !used {
			continue // the gateway says nothing about those
		}
		o.Accepted, o.Refused = o.Kind != s.refuse, ""
		if !o.Accepted {
			o.Refused = "no such secret"
		}
		s.objects[k], s.armed[k] = o, o
	}
}

// DeletePolicy opens at once the routes that still want it.
func (s *sim) DeletePolicy(ctx context.Context, o route.Object) error {
	delete(s.armed, o.Namespace+"/"+o.ID())
	return s.fake.DeletePolicy(ctx, o)
}

// take is the gateway taking in one route, or its deletion.
func (s *sim) take(k string) {
	r, ok := s.routes[k]
	if !ok {
		delete(s.taken, k)
		return
	}
	r.Status.Parents = []gwv1.RouteParentStatus{{Conditions: []metav1.Condition{{Type: "Accepted", Status: "True", ObservedGeneration: r.Generation}}}}
	s.routes[k], s.taken[k] = r, r
}

// crawl is like pass, with a gateway that takes routes in one by one.
func (s *sim) crawl(r *rand.Rand, check func()) {
	for range 1 + r.Intn(6) {
		s.cycle()
		all := maps.Clone(s.taken)
		maps.Copy(all, s.routes)
		keys := slices.Sorted(maps.Keys(all))
		r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		for _, k := range keys {
			s.take(k)
			check()
		}
		s.judge()
		s.now = s.now.Add(tick)
	}
}

// hidden tells whether any pod, also one about to go, has a private operation
// that could answer.
func (s *sim) hidden(path string) bool {
	for _, p := range s.pods {
		for t, public := range s.versions[p.version] {
			if !public && rx("^"+anyParam.ReplaceAllString(t, "[^/]+")+"$").MatchString(path) {
				return true
			}
		}
	}
	return false
}

var anyParam = regexp.MustCompile(`\{[^{}]*\}`)

func (s *sim) Pods(context.Context, config.Service) (*Pods, error) {
	byID := map[string]*PodVersion{}
	for _, p := range s.pods {
		p.served = p.served || p.ready
		v := byID[p.version]
		if v == nil {
			v = &PodVersion{ID: p.version, Phase: rollout.Leaving}
			byID[p.version] = v
		}
		switch {
		case p.deleting:
			continue
		case p.ready:
			v.Phase = rollout.Active
		case v.Phase == rollout.Leaving:
			v.Phase = rollout.Starting
		}
		v.Addresses = append(v.Addresses, p.name)
		if p.gated {
			v.Gated = append(v.Gated, p.name)
		}
	}
	out := &Pods{Target: s.target}
	for _, k := range slices.Sorted(maps.Keys(byID)) {
		out.Versions = append(out.Versions, *byID[k])
	}
	return out, nil
}

func (s *sim) find(name string) *pod {
	for _, p := range s.pods {
		if p.name == name {
			return p
		}
	}
	return nil
}

func (s *sim) EnsureService(_ context.Context, c config.Service, v PodVersion) (bool, error) {
	if v.ID == "" {
		s.t.Fatal("service for no version")
	}
	s.services[route.ServiceName(c.Name, v.ID)] = v.ID
	// Addresses come from another watch, which may be ahead or behind.
	return v.Phase == rollout.Active && (s.rnd == nil || s.rnd.Intn(4) > 0), nil
}

func (s *sim) VersionServices(context.Context, string) ([]VersionService, error) {
	var out []VersionService
	for n := range s.services {
		out = append(out, VersionService{n, "a"})
	}
	return out, nil
}

func (s *sim) DeleteService(_ context.Context, _, n string) error {
	for _, r := range s.taken {
		for _, v := range route.Versions(r) {
			if route.ServiceName("a", v) == n {
				s.t.Fatalf("service %s deleted while in use", n)
			}
		}
	}
	delete(s.services, n)
	return nil
}

func (s *sim) OpenGate(_ context.Context, _, name string) error {
	if !s.gate {
		s.t.Fatal("gate opened without permission")
	}
	s.find(name).gated = false
	return nil
}

func (s *sim) Tell(_ context.Context, _, name, msg string) error {
	s.told = append(s.told, name+": "+msg)
	return nil
}

func (s *sim) cycle() Result {
	e := Engine{Cluster: s, Instance: "default", Memory: s.memory, Now: func() time.Time { return s.now },
		FetchPod: func(_ context.Context, _ config.Service, a string) ([]byte, error) {
			p := s.find(a)
			if p == nil || !p.running || s.broken[p.version] {
				return nil, errors.New("connection refused")
			}
			var ops []string
			for path, public := range s.versions[p.version] {
				if public {
					ops = append(ops, "GET "+path)
				} else {
					ops = append(ops, "-GET "+path)
				}
			}
			slices.Sort(ops)
			d := doc(ops...)
			for path, a := range s.auths[p.version] {
				d = strings.Replace(d, `"`+path+`":{"get":{`, `"`+path+`":{"get":{"security":`+a+`,`, 1)
			}
			return []byte(d), nil
		},
		Fetch: func(context.Context, config.Service) ([]byte, error) { return []byte(s.whole), nil }}
	rs, err := e.Cycle(context.Background(), s.cfg)
	if len(rs) == 0 && err == nil {
		s.last = Result{}
		return s.last
	}
	if err != nil || rs[0].Err != nil && s.blind == nil {
		s.t.Fatal(err, rs)
	}
	for _, x := range s.hasty {
		for _, r := range s.routes {
			if slices.Contains(route.Holds(r), x[1]) {
				s.t.Fatalf("%s deleted while requests for %s still use it", x[0], x[1])
			}
		}
	}
	s.hasty = nil
	s.last = rs[0]
	return rs[0]
}

func (s *sim) add(version string) *pod {
	s.n++
	p := &pod{name: fmt.Sprintf("%s-%d", version, s.n), version: version, gated: s.gate}
	s.pods = append(s.pods, p)
	return p
}

// pass lets time go by, with the gateway and the controller at work.
func (s *sim) pass(d time.Duration) {
	for end := s.now.Add(d); s.now.Before(end); s.now = s.now.Add(tick) {
		s.cycle()
		s.sync()
	}
}

// hit returns the versions a request may land on, nil without a route.
func (s *sim) hit(path string) (versions []string, routed bool) {
	var best string
	rank := []int{-1, 0, 0}
	var to []string
	for k, r := range s.taken {
		for _, m := range route.Holds(r) {
			f := strings.SplitN(m, " ", 3)
			if f[0] == "OPTIONS" {
				continue // preflights, not what is asked here
			}
			var c []int
			switch {
			case f[1] == "Exact" && f[2] == path:
				c = []int{1, 0, -s.age[k]}
			case f[1] == "RegularExpression" && rx(f[2]).MatchString(path):
				c = []int{0, len(f[2]), -s.age[k]}
			default:
				continue
			}
			if slices.Compare(c, rank) > 0 {
				best, rank, to = k, c, route.Versions(r)
			}
		}
	}
	s.winner = best
	if best == "" {
		return nil, false
	}
	seen := map[string]bool{}
	for _, p := range s.pods {
		// The service may still send a request to a pod shutting down.
		p.served = p.served || p.ready
		if (p.ready && !p.deleting || s.late && p.served && p.deleting && len(to) == 0) && (len(to) == 0 || slices.Contains(to, p.version)) {
			seen[p.version] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), true
}

var rxs sync.Map

func rx(s string) *regexp.Regexp {
	if c, ok := rxs.Load(s); ok {
		return c.(*regexp.Regexp)
	}
	c := regexp.MustCompile(s)
	rxs.Store(s, c)
	return c
}

// answer is what a pod of a version says: 200, 403 for private, 404.
func (s *sim) answer(version, path string) int {
	code, _ := s.serve(version, path)
	return code
}

// serve also returns the path, in the document, that answers.
func (s *sim) serve(version, path string) (int, string) {
	segs := strings.Split(path, "/")
	best, code, by := "", 404, ""
	for t, public := range s.versions[version] {
		ts := strings.Split(t, "/")
		if len(ts) != len(segs) {
			continue
		}
		r, ok := "", true
		for i := range ts {
			if strings.HasPrefix(ts[i], "{") {
				r += "0"
			} else {
				r += "1"
				ok = ok && ts[i] == segs[i]
			}
		}
		if ok && (best == "" || r > best) {
			best, code, by = r, 403, t
			if public {
				code = 200
			}
		}
	}
	return code, by
}

func (s *sim) start(version string, n int) {
	s.target = version
	for range n {
		p := s.add(version)
		p.running = true
	}
	s.pass(5 * time.Second)
	for _, p := range s.pods {
		p.ready = !p.gated
	}
	s.pass(5 * time.Second)
}

func (s *sim) want(path string, versions string) {
	s.t.Helper()
	got, routed := s.hit(path)
	g := strings.Join(got, "+")
	if !routed {
		g = "404"
	}
	if g != versions {
		s.t.Fatalf("%s goes to %q, want %q", path, g, versions)
	}
}

func set(paths string) map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Fields(paths) {
		p, private := strings.CutPrefix(p, "-")
		out[p] = !private
	}
	return out
}

// levels ask more and more of callers.
var levels = []string{`[]`, `[{"oauth":[]}]`, `[{"oauth":["read"]}]`, `[{"oauth":["read","write"]}]`}

const withAuth = `
auth:
  oauth: {jwt: {issuer: "https://id", jwks: {uri: "https://id/jwks"}}}
  key: {apiKey: {secrets: [{name: keys}]}}
rateLimits:
  few: {requests: 5, per: minute, by: user}
  daily: {requests: 5, per: day, by: user}`

var yes = true

// secure turns authentication on.
func (s *sim) secure(extra ...string) {
	c, err := config.Parse([]byte(withAuth + base + svc("a", append(extra, "auth: {enabled: true}")...)))
	if err != nil {
		s.t.Fatal(err)
	}
	c.Services[0].Preflight = &yes
	s.cfg, s.auths, s.armed = c, map[string]map[string]string{}, map[string]route.Object{}
}

// enforced is what the route hit chose asks for, with the policies that the
// gateway has. A route whose policy is missing asks for nothing.
func (s *sim) enforced() string {
	r := s.taken[s.winner]
	for _, o := range s.armed {
		if o.Kind == route.SecurityKind && o.Used(r) {
			return route.LiveGroup(r).Auth
		}
	}
	return ""
}

// limited tells whether the gateway counts requests on the route hit chose.
func (s *sim) limited() bool {
	for _, o := range s.armed {
		if o.Kind == route.TrafficKind && o.Used(s.taken[s.winner]) {
			return true
		}
	}
	return false
}

func (s *sim) declared(version, path string) string {
	a, ok := s.auths[version][path]
	if !ok {
		return ""
	}
	d, err := spec.Parse([]byte(`{"openapi":"3.0.0","paths":{"/x":{"get":{"security":` + a + `}}}}`))
	if err != nil {
		s.t.Fatal(err)
	}
	p, err := policy.New(s.cfg, s.cfg.Services[0]).Resolve(d.Operations[0])
	if err != nil {
		s.t.Fatal(err)
	}
	return p.Auth
}

// unsettled tells whether versions disagree about callers: the expression of
// a path also depends on its neighbours.
func (s *sim) unsettled(path string) bool {
	seen := map[string]bool{}
	for _, p := range s.pods {
		seen[fmt.Sprint(s.auths[p.version])] = true
	}
	return len(seen) > 1 && path != "/stable" && path != "/s/{id}"
}

// asks lists every endpoint with what it wants from callers.
func (s *sim) asks() string {
	var out []string
	for _, r := range s.taken {
		for _, k := range route.Holds(r) {
			out = append(out, k+" "+policy.DecodeAuth(route.LiveGroup(r).Auth).Names())
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func TestRollingUpdate(t *testing.T) {
	s := newSim(t, false)
	s.versions["v1"] = set("/same /old /o/{id}")
	s.versions["v2"] = set("/same /new /o/{id} -/o/export")
	s.start("v1", 2)
	s.want("/old", "v1")
	if len(s.services) != 0 {
		t.Fatal("no need for services yet")
	}

	s.target = "v2"
	p := s.add("v2")
	p.running = true
	s.pass(3 * time.Second) // read before it takes traffic
	s.want("/new", "404")
	s.want("/o/export", "404")
	s.want("/old", "v1")
	p.ready = true
	s.want("/old", "v1") // without waiting for a cycle
	s.want("/same", "v1+v2")
	s.want("/o/7", "v1+v2")
	s.pass(3 * time.Second)
	s.want("/new", "v2")
	s.want("/old", "v1")
	if s.last.Rollout == "" || len(s.last.Pinned) != 2 {
		t.Fatalf("%q %v", s.last.Rollout, s.last.Pinned)
	}

	s.memory = NewMemory() // restarted
	for _, p := range s.pods {
		if p.version == "v1" {
			p.ready, p.deleting = false, true
		}
	}
	s.want("/same", "v2")
	s.pass(3 * time.Second)
	s.want("/old", "404")
	s.want("/new", "v2")
	s.pods = slices.DeleteFunc(s.pods, func(p *pod) bool { return p.deleting })
	s.pass(2 * time.Minute)
	s.want("/new", "v2")
	s.want("/same", "v2")
	if len(s.services) != 0 || len(s.routes) != 1 || len(s.last.Pinned) != 0 {
		t.Fatalf("left behind: %v, %d routes", s.services, len(s.routes))
	}
}

func TestFailedReleaseChangesNothing(t *testing.T) {
	s := newSim(t, false)
	s.versions["v1"], s.versions["v2"] = set("/same /old /revoked"), set("/same /new -/revoked")
	s.start("v1", 2)
	s.target = "v2"
	s.add("v2").running = true // never ready
	for range 20 {
		s.pass(10 * time.Second)
		s.want("/same", "v1")
		s.want("/old", "v1")
		s.want("/revoked", "v1")
		s.want("/new", "404")
	}
	s.target = "v1"
	s.pods = s.pods[:2]
	s.pass(2 * time.Minute)
	s.want("/old", "v1")
	if len(s.services) != 0 {
		t.Fatal("services left behind")
	}
}

func TestUnreadableVersionOpensNothing(t *testing.T) {
	s := newSim(t, false)
	s.versions["v1"], s.versions["v2"] = set("/same"), set("/same /new")
	s.start("v1", 1)
	s.broken["v2"] = true
	s.target = "v2"
	p := s.add("v2")
	p.running, p.ready = true, true
	s.pass(5 * time.Second)
	s.want("/same", "v1+v2")
	s.want("/new", "404")
	if s.last.SpecErr == nil {
		t.Fatal("not reported")
	}
}

func TestNoPodsKeepsRoutes(t *testing.T) {
	s := newSim(t, false)
	s.versions["v1"], s.versions["v2"] = set("/same /old"), set("/same /new")
	s.start("v1", 1)
	s.pods = nil
	s.pass(time.Minute)
	s.want("/same", "")
	s.target = "v2"
	p := s.add("v2")
	p.running = true
	s.pass(time.Minute)
	s.want("/old", "")
	p.ready = true
	s.pass(5 * time.Second)
	s.want("/old", "404")
	s.want("/new", "v2")
}

func TestRemovalPoliciesByVersion(t *testing.T) {
	many := func(n int) string {
		out := ""
		for i := range n {
			out += fmt.Sprintf(" /p%d", i)
		}
		return out
	}
	for _, tt := range []struct{ policy, old, during, after, later string }{
		{"drain", "/same /old", "v1", "404", "404"},
		{"immediate", "/same /old", "404", "404", "404"},
		{"delayed", "/same /old", "v1", "v2", "404"},
		{"manual", "/same /old", "v1", "v2", "v2"},
		{"drain", "/same /old" + many(8), "v1", "v2", "v2"}, // too many at once
		{"immediate", "/same /old" + many(8), "v1", "v2", "v2"},
	} {
		s := newSim(t, false, "removal: {policy: "+tt.policy+"}")
		s.versions["v1"], s.versions["v2"] = set(tt.old), set("/same")
		s.start("v1", 1)
		s.target = "v2"
		p := s.add("v2")
		p.running, p.ready = true, true
		s.pass(5 * time.Second)
		s.want("/old", tt.during)
		s.pods = s.pods[1:]
		s.pass(5 * time.Second)
		s.want("/old", tt.after)
		s.now = s.now.Add(6 * time.Minute)
		s.pass(5 * time.Second)
		s.want("/old", tt.later)
	}
}

func TestGate(t *testing.T) {
	s := newSim(t, true)
	s.versions["v1"], s.versions["v2"] = set("/o/{id}"), set("/o/{id} -/o/export")
	s.start("v1", 1)
	if s.pods[0].gated {
		t.Fatal("the first pod is still waiting")
	}
	s.target = "v2"
	p := s.add("v2")
	s.pass(30 * time.Second) // starting: no document yet
	if !p.gated || s.last.Gated != 1 || len(s.told) != 1 {
		t.Fatalf("gated %v, told %v", p.gated, s.told)
	}
	p.running = true
	s.cycle()
	if !p.gated {
		t.Fatal("opened before the routes were in place")
	}
	s.pass(4 * time.Second)
	if p.gated {
		t.Fatal("not opened")
	}
	s.want("/o/export", "404")
	p = s.add("v2") // one more of a known version
	s.cycle()
	if p.gated {
		t.Fatal("a known version had to wait")
	}

	s = newSim(t, true)
	s.cfg.Services[0].Rollout.ReadinessGate = new(bool)
	s.versions["v1"] = set("/x")
	s.target = "v1"
	s.add("v1").running = true
	if r := s.cycle(); len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "never be ready") {
		t.Fatalf("%v", r.Warnings)
	}
}

// TestRandomReleases runs random releases, failures, rollbacks and restarts.
// With the gate every request must always land on a pod that has the operation
// and makes it public. Without, that holds once the controller has caught up;
// paths that no version touches must work all the time.
func TestRandomReleases(t *testing.T) {
	const parts = 8
	for i := range parts {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			randomReleases(t, i, parts, false)
		})
	}
}

// TestRandomPolicies is the same with authentication that changes too: a pod
// must never get a request that its own document would have stopped.
func TestRandomPolicies(t *testing.T) {
	const parts = 8
	for i := range parts {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			randomReleases(t, i, parts, true)
		})
	}
}

func randomReleases(t *testing.T, first, step int, policies bool) {
	words := []string{"/a", "/b", "/b/{x}", "/b/c", "/b/d", "/{y}/c", "/e", "/{z}"}
	requests := []string{"/a", "/b", "/b/c", "/b/d", "/b/zz", "/zz/c", "/e", "/zz", "/stable", "/s/1"}
	rounds := 240
	if testing.Short() {
		rounds = 24
	}
	if policies {
		rounds /= 2 // twice as slow
	}
	if n, err := strconv.Atoi(os.Getenv("ROUNDS")); err == nil {
		rounds = n
	}
	pinned, releases := 0, 0
	for seed := first; seed < rounds; seed += step {
		r := rand.New(rand.NewSource(int64(seed)))
		gate := seed/step%2 == 0
		s := newSim(t, gate, "maxRemovalPercent: 100")
		s.late, s.rnd = true, r
		if policies {
			s.secure("maxRemovalPercent: 100", "rateLimit: daily", fmt.Sprintf("rollout: {readinessGate: %v}", gate))
		}
		version := 0
		mutate := func(old map[string]bool) string {
			version++
			id := fmt.Sprintf("v%d", version)
			v := map[string]bool{"/stable": true, "/s/{id}": true}
			for _, w := range words {
				public, had := old[w]
				switch {
				case r.Intn(4) == 0 && had:
				case r.Intn(4) == 0:
					v[w] = r.Intn(3) > 0
				case had:
					v[w] = public
				}
			}
			s.versions[id] = v
			if policies {
				s.auths[id] = map[string]string{}
				for _, w := range slices.Sorted(maps.Keys(v)) {
					s.auths[id][w] = levels[0]
					if a, had := s.auths[s.target][w]; had {
						s.auths[id][w] = a
					}
					if w != "/stable" && w != "/s/{id}" && r.Intn(3) == 0 {
						s.auths[id][w] = levels[r.Intn(len(levels))]
					}
				}
			}
			return id
		}
		s.start(mutate(nil), 3)
		before, by := map[string]bool{}, map[string]string{}
		check := func(when string, strict bool) {
			t.Helper()
			for _, q := range requests {
				vs, routed := s.hit(q)
				public, same := !s.hidden(q), ""
				for _, p := range s.pods {
					if !p.ready {
						continue
					}
					// Between different operations there may be a gap.
					c, t := s.serve(p.version, q)
					public = public && c == 200 && (same == "" || same == t)
					same = t
				}
				if by[q] != same {
					before[q], by[q] = false, same
				}
				if policies && strings.Contains(same, "{") && s.unsettled(same) {
					before[q] = false // rules and expression may change at once
				}
				if public && before[q] && !routed {
					t.Fatalf("seed %d, %s: %s was lost\nversions %v\npinned %v\nroutes %s", seed, when, q, s.versions, s.last.Pinned, s.matches())
				}
				before[q] = public && routed
				stable := q == "/stable" || q == "/s/1"
				if stable && len(vs) == 0 {
					t.Fatalf("seed %d, %s: %s has nowhere to go", seed, when, q)
				}
				if !strict && !stable || !routed {
					continue
				}
				if policies && len(vs) > 0 && !s.limited() {
					t.Fatalf("seed %d, %s: nobody counts %s on %s", seed, when, q, s.winner)
				}
				for _, v := range vs {
					if _, op := s.serve(v, q); policies && !policy.Tighter(s.enforced(), s.declared(v, op)) {
						t.Fatalf("seed %d, %s: %s reaches %s of %s through %s, which asks %q instead of %q\nversions %v\nauths %v",
							seed, when, q, op, v, s.winner, s.enforced(), s.declared(v, op), s.versions, s.auths)
					}
					if c := s.answer(v, q); c != 200 {
						t.Fatalf("seed %d, %s: %s gets %d from %s\nversions %v\npinned %v\nroutes %s", seed, when, q, c, v, s.versions, s.last.Pinned, s.matches())
					}
				}
			}
			pinned += len(s.last.Pinned)
		}
		check("start", true)
		for range 60 {
			switch r.Intn(12) {
			case 0: // a release, good or bad, possibly over another
				id := mutate(s.versions[s.target])
				s.target = id
				s.broken[id] = r.Intn(5) == 0
				releases++
			case 1: // a rollback
				if old := fmt.Sprintf("v%d", 1+r.Intn(version)); !s.broken[old] {
					s.target = old
				}
			case 2:
				s.memory = NewMemory()
			case 3, 4: // surge
				waiting := 0
				for _, p := range s.pods {
					if !p.deleting && !p.ready {
						waiting++
					}
				}
				ready := 0
				for _, p := range s.pods {
					if p.ready && p.version == s.target && !p.deleting {
						ready++
					}
				}
				if waiting == 0 && ready < 3 {
					s.add(s.target)
				}
			case 10:
				s.crawl(r, func() { check("crawl", gate) })
			case 5, 6:
				for _, p := range s.pods {
					if !p.running && !s.broken[p.version] {
						p.running = true
						break
					}
				}
			case 7, 8: // probes pass, and an old pod leaves
				for _, p := range s.pods {
					if p.running && !p.ready && !p.deleting && !p.gated {
						p.ready = true
						for _, o := range s.pods {
							if o.version != s.target && !o.deleting {
								o.deleting, o.ready = true, false
								break
							}
						}
						break
					}
				}
			case 9:
				s.pods = slices.DeleteFunc(s.pods, func(p *pod) bool { return p.deleting })
			default:
				s.pass(time.Duration(1+r.Intn(8)) * tick)
			}
			check("step", gate)
		}
		// Let the last release finish, with a version that works.
		if s.broken[s.target] {
			s.target = mutate(s.versions["v1"])
		}
		s.pass(5 * time.Second)
		for range 3 {
			s.add(s.target).running = true
		}
		s.pass(10 * time.Second)
		for _, p := range s.pods {
			if p.gated && p.version == s.target && p.running {
				t.Fatalf("seed %d: %s is still waiting", seed, p.name)
			}
			p.ready = p.version == s.target && p.running && !p.gated
			p.deleting = p.version != s.target
		}
		s.pass(5 * time.Second)
		check("end", true)
		s.pods = slices.DeleteFunc(s.pods, func(p *pod) bool { return p.deleting })
		s.pass(90 * time.Second)
		check("rest", true)
		if len(s.services) != 0 {
			t.Fatalf("seed %d: services left behind: %v", seed, s.services)
		}
		fresh := newSim(t, gate, "maxRemovalPercent: 100")
		fresh.versions = s.versions
		if writes := s.writes; policies {
			s.pass(10 * time.Second)
			if s.writes != writes {
				t.Fatalf("seed %d: still writing after a long calm", seed)
			}
		}
		if policies {
			fresh.secure("maxRemovalPercent: 100", "rateLimit: daily", fmt.Sprintf("rollout: {readinessGate: %v}", gate))
			fresh.auths = s.auths
			if len(s.objects) != len(s.last.Policies) {
				t.Fatalf("seed %d: %d policies, %d wanted", seed, len(s.objects), len(s.last.Policies))
			}
		}
		fresh.start(s.target, 1)
		if a, b := s.matches(), fresh.matches(); a != b {
			t.Fatalf("seed %d: history matters:\n%s\n%s", seed, a, b)
		}
		if a, b := s.asks(), fresh.asks(); a != b {
			t.Fatalf("seed %d: history matters for policies:\n%s\n%s", seed, a, b)
		}
	}
	if pinned < rounds/step || releases < rounds/step {
		t.Fatalf("the test proves little: %d pinned, %d releases", pinned, releases)
	}
}
