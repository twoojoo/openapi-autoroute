package server

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/twoojoo/openapi-autoroute/internal/engine"
)

func TestHandler(t *testing.T) {
	s := New()
	get := func(p string) (int, string) {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w.Code, w.Body.String()
	}
	want := func(when string, health, ready int) {
		t.Helper()
		h, _ := get("/healthz")
		r, _ := get("/readyz")
		if h != health || r != ready {
			t.Errorf("%s: healthz %d, readyz %d", when, h, r)
		}
	}
	want("waiting for the lease", 200, 200)
	s.Leading()
	want("before the first cycle", 200, 503)
	s.Observe([]engine.Result{{Service: "a", Pending: 2, Rejected: []string{"route", "policy"}, Refused: 1, SpecErr: errors.New("down")}, {Service: "b", Changed: true}}, time.Second)
	want("after a cycle", 200, 200)
	_, m := get("/metrics")
	for _, l := range []string{`autoroute_pending_removals{service="a"} 2`, `autoroute_spec_up{service="a"} 0`,
		`autoroute_rejected_routes{service="a"} 1`, `autoroute_rejected_policies{service="a"} 1`,
		`autoroute_spec_up{service="b"} 1`, `autoroute_changes_total{service="b"} 1`} {
		if !strings.Contains(m, l) {
			t.Errorf("metrics lack %s", l)
		}
	}
	s.Observe([]engine.Result{{Service: "b"}}, time.Second)
	if _, m := get("/metrics"); strings.Contains(m, `autoroute_spec_up{service="a"}`) {
		t.Error("a removed service is still reported")
	}
	s.beat.Store(time.Now().Add(-time.Hour).Unix())
	want("stuck", 503, 200)
}
