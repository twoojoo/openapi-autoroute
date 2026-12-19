package engine

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/route"
)

// guarded is a service with one version and one path that wants a token.
func guarded(t *testing.T, auth string, extra ...string) *sim {
	s := newSim(t, false)
	s.secure(extra...)
	s.versions["v1"] = set("/a")
	s.auths["v1"] = map[string]string{"/a": auth}
	return s
}

func (s *sim) wants(t *testing.T, path, auth string) {
	t.Helper()
	s.hit(path)
	if s.winner == "" {
		t.Fatalf("%s is not published", path)
	}
	if got := policy.DecodeAuth(s.enforced()).Names(); got != auth {
		t.Errorf("%s asks for %q, want %q", path, got, auth)
	}
}

func (s *sim) closed(t *testing.T, path string) {
	t.Helper()
	if s.hit(path); s.winner != "" {
		t.Errorf("%s is published by %s", path, s.winner)
	}
}

func TestPublishedOnlyWithItsPolicy(t *testing.T) {
	s := guarded(t, levels[1])
	s.start("v1", 1)
	s.wants(t, "/a", "jwt oauth")
	if len(s.objects) != 1 {
		t.Errorf("policies: %v", s.objects)
	}

	// Deleted by hand: it comes back at the next cycle.
	for k := range s.objects {
		delete(s.objects, k)
	}
	s.pass(10 * time.Second)
	s.wants(t, "/a", "jwt oauth")

	// Edited by hand: the same.
	for k, o := range s.objects {
		o.Spec = map[string]any{"jwt": map[string]any{"optional": true}}
		s.objects[k] = o
	}
	s.pass(10 * time.Second)
	for _, o := range s.objects {
		if jwt := o.Spec["jwt"].(map[string]any); jwt["optional"] != false {
			t.Errorf("left as it was: %v", o.Spec)
		}
	}

	// No policy stays behind.
	s.cfg.Services = nil
	s.cfg.Defaults.Removal.Policy = config.RemovalImmediate
	for range 10 {
		s.pass(10 * time.Second)
	}
	if len(s.objects) != 0 || len(s.states) != 0 {
		t.Errorf("left: %v %v", s.objects, s.states)
	}
}

func TestRefusedPolicyStaysClosed(t *testing.T) {
	s := guarded(t, levels[1])
	s.refuse = route.SecurityKind
	s.start("v1", 1)
	s.closed(t, "/a")
	if s.last.Refused != 1 || !strings.Contains(strings.Join(s.last.Rejected, ""), "no such secret") {
		t.Errorf("refused %d, %v", s.last.Refused, s.last.Rejected)
	}
	s.refuse = ""
	s.pass(10 * time.Second)
	s.wants(t, "/a", "jwt oauth")

	// A stricter rule that cannot work closes what was open before.
	s = guarded(t, levels[0])
	s.start("v1", 1)
	s.wants(t, "/a", "")
	s.refuse = route.SecurityKind
	s.auths["v2"], s.versions["v2"] = map[string]string{"/a": levels[1]}, s.versions["v1"]
	s.target, s.pods = "v2", nil
	s.start("v2", 1)
	s.closed(t, "/a")
}

func TestUndeclaredIsNotPublished(t *testing.T) {
	s := guarded(t, levels[1])
	delete(s.auths["v1"], "/a")
	s.start("v1", 1)
	s.closed(t, "/a")
	if len(s.last.Skipped) != 1 || !strings.Contains(s.last.Skipped[0].Reason, "does not say who") {
		t.Errorf("skipped %v", s.last.Skipped)
	}
}

func TestLastingCountersKeepTheirRoute(t *testing.T) {
	s := guarded(t, levels[1], "rateLimit: daily")
	s.start("v1", 1)
	s.wants(t, "/a", "jwt oauth")
	before := s.winner
	s.versions["v2"] = set("/a /b")
	s.auths["v2"] = map[string]string{"/a": levels[2], "/b": levels[2]}
	s.target, s.pods = "v2", nil
	s.start("v2", 1)
	s.wants(t, "/a", "jwt oauth(read)")
	if s.winner != before {
		t.Errorf("%s became %s", before, s.winner)
	}
	if s.wants(t, "/b", "jwt oauth(read)"); s.winner == before {
		t.Error("two endpoints share a counter")
	}
	s.pass(30 * time.Second)
	if len(s.objects) != 2 {
		t.Errorf("policies for two endpoints with the same profile: %v", sortedKeys(s.objects))
	}
	// A refused rule that asks for more closes the route it was to change.
	s.refuse = route.SecurityKind
	s.auths["v3"], s.versions["v3"] = map[string]string{"/a": levels[3], "/b": levels[2]}, s.versions["v2"]
	s.target, s.pods = "v3", nil
	s.start("v3", 1)
	s.closed(t, "/a")
}

// While its fixed route gets other policies, an endpoint stays where it is.
// How long the new pod takes matters: the fixed route is emptied first, and
// deleted some seconds later.
func TestLastingCountersLeaveNoGap(t *testing.T) {
	for _, wait := range []int{1, 2, 4, 8, 12, 24} {
		for from := range levels {
			for to := range levels {
				s := guarded(t, levels[from], "rateLimit: daily")
				s.versions["v2"] = set("/a")
				s.auths["v2"] = map[string]string{"/a": levels[to]}
				s.start("v1", 1)
				s.pass(10 * time.Second)
				step := func(n int, when string) {
					for range n {
						s.pass(tick)
						if s.hit("/a"); s.winner == "" {
							t.Fatalf("%s to %s, ready after %d, %s: not published", levels[from], levels[to], wait, when)
						}
					}
				}
				old := s.pods[0]
				s.target = "v2"
				p := s.add("v2")
				p.running = true
				step(wait, "running")
				p.ready = true
				step(20, "ready")
				old.deleting, old.ready = true, false
				step(20, "leaving")
				s.pods = []*pod{p}
				step(40, "gone")
				s.wants(t, "/a", policy.DecodeAuth(s.declared("v2", "/a")).Names())
			}
		}
	}
}

func TestPoliciesCannotBeRead(t *testing.T) {
	s := guarded(t, levels[1])
	s.blind = errors.Join(ErrNoPolicies, errors.New("forbidden"))
	s.start("v1", 1)
	if s.last.Err == nil {
		t.Error("no error")
	}
	// What is still there when the configuration asks for none is only a warning.
	s = guarded(t, levels[1])
	s.start("v1", 1)
	plain, err := config.Parse([]byte(base + svc("a")))
	if err != nil {
		t.Fatal(err)
	}
	s.cfg, s.blind = plain, errors.Join(ErrNoPolicies, errors.New("forbidden"))
	s.cycle() // told while it happens, as nothing can tell when it is over
	if s.last.Err != nil || !strings.Contains(strings.Join(s.last.Warnings, ""), "by hand") {
		t.Errorf("%v, warnings %v", s.last.Err, s.last.Warnings)
	}
	s.pass(10 * time.Second)
	s.wants(t, "/a", "")
}

// TestLooserDocumentSettles is for services whose versions are not visible.
func TestLooserDocumentSettles(t *testing.T) {
	const open, locked = `"security":[]`, `"security":[{"oauth":[]}]`
	doc := func(security string) string {
		return `{"openapi":"3.0.0","paths":{"/a":{"get":{"x-autoroute-expose":true,` + security + `}}}}`
	}
	c, err := config.Parse([]byte(withAuth + base + svc("a", "auth: {enabled: true}", "settle: 1m", "rollout: {byVersion: false}")))
	if err != nil {
		t.Fatal(err)
	}
	s := newSim(t, false)
	s.cfg, s.whole = c, doc(locked)
	s.armed = map[string]route.Object{}
	asks := func() string {
		s.pass(10 * time.Second)
		s.hit("/a")
		return policy.DecodeAuth(s.enforced()).Names()
	}
	if got := asks(); got != "jwt oauth" {
		t.Fatalf("first: %q", got)
	}
	s.whole = doc(open)
	s.cycle()
	s.hit("/a")
	if got := policy.DecodeAuth(s.enforced()).Names(); got != "jwt oauth" || len(s.last.Settling) != 1 {
		t.Errorf("opened at once: %q, %v", got, s.last.Settling)
	}
	s.now = s.now.Add(2 * time.Minute)
	if got := asks(); got != "" {
		t.Errorf("never opens: %q", got)
	}
	s.whole = doc(locked)
	if got := asks(); got != "jwt oauth" {
		t.Errorf("a stricter document waits: %q", got)
	}
}

func TestGatewayPolicyWarning(t *testing.T) {
	s := guarded(t, levels[1])
	s.above = []GatewayPolicy{{"default", "waf", "gw"}, {"shop", "mine", "gw"}, {"shop", "else", "other"}}
	s.start("v1", 1)
	n := 0
	for _, w := range s.last.Warnings {
		if strings.Contains(w, "does not apply") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("warnings %v", s.last.Warnings)
	}
}

func TestNothingChangesWithoutPolicies(t *testing.T) {
	run := func(op string) *world {
		w := newWorld(t, svc("a"))
		w.docs["a"] = `{"openapi":"3.0.0","paths":{"/a":{"get":{"x-autoroute-expose":true` + op + `}}}}`
		w.cycle()
		return w
	}
	a, b := run(``), run(`,"security":[{"oauth":["x"]}]`)
	if !reflect.DeepEqual(a.f.routes, b.f.routes) || !reflect.DeepEqual(a.f.states, b.f.states) || len(b.f.objects) != 0 {
		t.Errorf("security matters without auth:\n%+v\n%+v", a.f.routes, b.f.routes)
	}
}
