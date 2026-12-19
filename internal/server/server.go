// Package server exposes health checks and metrics.
package server

import (
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/twoojoo/openapi-autoroute/internal/engine"
)

type Server struct {
	beat      atomic.Int64 // last finished cycle, unix seconds
	stale     atomic.Int64 // seconds without a cycle before it counts as stuck
	leader    atomic.Bool
	reg       *prometheus.Registry
	endpoints *prometheus.GaugeVec
	skipped   *prometheus.GaugeVec
	pending   *prometheus.GaugeVec
	settling  *prometheus.GaugeVec
	held      *prometheus.GaugeVec
	versions  *prometheus.GaugeVec
	pinned    *prometheus.GaugeVec
	gated     *prometheus.GaugeVec
	specOK    *prometheus.GaugeVec
	specTime  *prometheus.GaugeVec
	rejected  *prometheus.GaugeVec
	policies  *prometheus.GaugeVec
	refused   *prometheus.GaugeVec
	errors    *prometheus.CounterVec
	changes   *prometheus.CounterVec
	configOK  prometheus.Gauge
	cycleTime prometheus.Gauge
	duration  prometheus.Histogram
}

func New() *Server {
	s := &Server{reg: prometheus.NewRegistry()}
	gauge := func(name, help string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: "autoroute", Name: name, Help: help}, []string{"service"})
		s.reg.MustRegister(g)
		return g
	}
	counter := func(name, help string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "autoroute", Name: name, Help: help}, []string{"service"})
		s.reg.MustRegister(c)
		return c
	}
	s.endpoints = gauge("endpoints", "Matches published for the service.")
	s.skipped = gauge("skipped_operations", "Public operations that could not be published safely.")
	s.settling = gauge("settling_changes", "Operations whose document became more permissive, not applied yet.")
	s.pending = gauge("pending_removals", "Operations missing from the document and still routed.")
	s.held = gauge("removals_held", "1 when too many operations disappeared at once and removal is suspended.")
	s.versions = gauge("rolling_out", "1 while several versions of the service run side by side.")
	s.pinned = gauge("pinned_endpoints", "Matches that go only to some versions of the service.")
	s.gated = gauge("gated_pods", "Pods waiting for their routes before they become ready.")
	s.specOK = gauge("spec_up", "1 when the last download of the document was usable.")
	s.specTime = gauge("spec_last_success_timestamp_seconds", "When the document was last usable.")
	s.rejected = gauge("rejected_routes", "Routes the gateway did not accept.")
	s.policies = gauge("policies", "Policies of Envoy Gateway in use for the service.")
	s.refused = gauge("rejected_policies", "Policies the gateway did not accept: new endpoints that need them stay closed.")
	s.errors = counter("errors_total", "Cycles in which the cluster could not be updated.")
	s.changes = counter("changes_total", "Cycles that changed at least one route.")
	s.configOK = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "autoroute", Name: "config_up", Help: "0 when the configuration file is invalid and the previous one is in use."})
	s.cycleTime = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "autoroute", Name: "last_cycle_timestamp_seconds", Help: "When the last cycle finished."})
	s.duration = prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: "autoroute", Name: "cycle_duration_seconds", Help: "How long cycles take.",
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30}})
	s.reg.MustRegister(s.configOK, s.cycleTime, s.duration, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	s.configOK.Set(1)
	return s
}

// Took records how long a cycle was.
func (s *Server) Took(d time.Duration) { s.duration.Observe(d.Seconds()) }

func (s *Server) ConfigOK(ok bool) { s.configOK.Set(b2f(ok)) }
func (s *Server) Leading()         { s.leader.Store(true) }

// Observe records a finished cycle. interval tells when the next is due.
func (s *Server) Observe(rs []engine.Result, interval time.Duration) {
	for _, g := range []*prometheus.GaugeVec{s.endpoints, s.skipped, s.pending, s.settling, s.held, s.specOK, s.rejected, s.versions, s.pinned, s.gated, s.policies, s.refused} {
		g.Reset()
	}
	for _, r := range rs {
		s.endpoints.WithLabelValues(r.Service).Set(float64(len(r.Endpoints)))
		s.skipped.WithLabelValues(r.Service).Set(float64(len(r.Skipped)))
		s.pending.WithLabelValues(r.Service).Set(float64(r.Pending))
		s.settling.WithLabelValues(r.Service).Set(float64(len(r.Settling)))
		s.held.WithLabelValues(r.Service).Set(b2f(r.Held))
		s.rejected.WithLabelValues(r.Service).Set(float64(len(r.Rejected) - r.Refused))
		s.policies.WithLabelValues(r.Service).Set(float64(len(r.Policies)))
		s.refused.WithLabelValues(r.Service).Set(float64(r.Refused))
		s.versions.WithLabelValues(r.Service).Set(b2f(r.Rollout != ""))
		s.pinned.WithLabelValues(r.Service).Set(float64(len(r.Pinned)))
		s.gated.WithLabelValues(r.Service).Set(float64(r.Gated))
		if !r.Removed {
			s.specOK.WithLabelValues(r.Service).Set(b2f(r.SpecErr == nil))
			if r.SpecErr == nil {
				s.specTime.WithLabelValues(r.Service).SetToCurrentTime()
			}
		}
		if r.Err != nil {
			s.errors.WithLabelValues(r.Service).Inc()
		}
		if r.Changed {
			s.changes.WithLabelValues(r.Service).Inc()
		}
	}
	s.Beat(interval)
}

// Beat records that the loop is alive even when a cycle failed.
func (s *Server) Beat(interval time.Duration) {
	s.beat.Store(time.Now().Unix())
	s.stale.Store(int64((3*interval + 2*time.Minute).Seconds()))
	s.cycleTime.SetToCurrentTime()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// Alive unless the loop is stuck. Waiting for leadership is fine.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if b := s.beat.Load(); s.leader.Load() && b > 0 && time.Now().Unix()-b > s.stale.Load() {
			http.Error(w, "no cycle finished recently", http.StatusServiceUnavailable)
			return
		}
		_, _ = strings.NewReader("ok\n").WriteTo(w)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.leader.Load() && s.beat.Load() == 0 {
			http.Error(w, "first cycle not finished", http.StatusServiceUnavailable)
			return
		}
		_, _ = strings.NewReader("ok\n").WriteTo(w)
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
	return mux
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
