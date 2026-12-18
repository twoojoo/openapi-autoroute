// Package engine runs the reconciliation: documents in, routes out.
package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/conversion"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

// Cluster is everything the engine needs from Kubernetes.
type Cluster interface {
	// Routes returns the routes of this instance in a namespace.
	Routes(ctx context.Context, namespace string) ([]gwv1.HTTPRoute, error)
	// ForeignRoutes returns the routes of the whole cluster managed by others.
	ForeignRoutes(ctx context.Context) ([]gwv1.HTTPRoute, error)
	// Apply must refuse to overwrite a route of someone else.
	Apply(ctx context.Context, r gwv1.HTTPRoute) error
	Delete(ctx context.Context, r gwv1.HTTPRoute) error
	States(ctx context.Context) (map[string]state.Service, error)
	SaveState(ctx context.Context, s state.Service) error
	DeleteState(ctx context.Context, name string) error
}

// semantic treats nil and empty alike. Plain times are not among the types the
// Kubernetes helper knows, and it panics on them.
var semantic = func() conversion.Equalities {
	e := equality.Semantic.Copy()
	if err := e.AddFunc(time.Time.Equal); err != nil {
		panic(err)
	}
	return e
}()

type Engine struct {
	Cluster  Cluster
	Instance string
	Fetch    func(ctx context.Context, s config.Service) ([]byte, error)
	Now      func() time.Time
}

// Result describes what happened to one service in one cycle.
type Result struct {
	Service   string
	Namespace string
	// Removed is true for a service that is no longer in the configuration.
	Removed   bool
	Endpoints []expose.Endpoint
	Skipped   []expose.Skipped
	Warnings  []string
	Pending   int
	Held      bool
	// Settling lists operations whose document became more permissive too
	// recently to be believed.
	Settling []string
	Routes   []gwv1.HTTPRoute
	Added    []string
	Dropped  []string
	Changed  bool
	// SpecErr means the document could not be used: the routes were kept.
	SpecErr error
	// Err means the cluster could not be brought to the desired state.
	Err error
	// Rejected lists routes the gateway did not accept.
	Rejected []string
}

// Cycle reconciles every service once. The error is for failures that stop
// the whole cycle; those of a single service are in its result.
func (e *Engine) Cycle(ctx context.Context, cfg *config.Config) ([]Result, error) {
	states, err := e.Cluster.States(ctx)
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	namespaces := map[string]bool{}
	for _, s := range cfg.Services {
		namespaces[s.Namespace] = true
	}
	for _, s := range states {
		namespaces[s.Namespace] = true
		for _, ns := range s.Former {
			namespaces[ns] = true
		}
	}
	live := map[string][]gwv1.HTTPRoute{}
	listErr := map[string]error{}
	for ns := range namespaces {
		rs, err := e.Cluster.Routes(ctx, ns)
		if err != nil {
			listErr[ns] = fmt.Errorf("list routes in %s: %w", ns, err)
			continue
		}
		for _, r := range rs {
			name := r.Labels[route.ServiceLabel]
			live[name] = append(live[name], r)
		}
	}
	// Lost state: start again from what the routes say they hold.
	for name, rs := range live {
		if _, ok := states[name]; !ok {
			states[name] = state.Service{Name: name, Namespace: rs[0].Namespace, Ops: route.Recover(rs)}
		}
	}
	var foreign []gwv1.HTTPRoute
	var foreignErr error
	if *cfg.ConflictCheck {
		foreign, foreignErr = e.Cluster.ForeignRoutes(ctx)
	}

	docs := e.fetchAll(ctx, cfg.Services)
	claims := map[string]string{}
	configured := map[string]bool{}
	var results []Result
	for i, svc := range cfg.Services {
		configured[svc.Name] = true
		prev, known := states[svc.Name]
		errs := []error{listErr[svc.Namespace]}
		for _, ns := range former(prev, svc.Namespace) {
			errs = append(errs, listErr[ns])
		}
		if err := errors.Join(errs...); err != nil {
			results = append(results, Result{Service: svc.Name, Namespace: svc.Namespace, Err: err})
			continue
		}
		r := e.reconcile(ctx, svc, docs[i], prev, known, live[svc.Name], claims)
		if foreignErr != nil {
			r.Warnings = append(r.Warnings, "conflict check failed: "+foreignErr.Error())
		}
		r.Warnings = append(r.Warnings, widerRoutes(svc, r.Endpoints, foreign)...)
		results = append(results, r)
	}
	for _, name := range sortedKeys(states) {
		if !configured[name] {
			s := states[name]
			r := Result{Service: name, Namespace: s.Namespace, Removed: true, Err: listErr[s.Namespace]}
			if r.Err == nil {
				e.retire(ctx, cfg.Defaults.Removal, s, live[name], &r)
			}
			results = append(results, r)
		}
	}
	return results, nil
}

type fetched struct {
	doc *spec.Document
	err error
}

func (e *Engine) fetchAll(ctx context.Context, svcs []config.Service) []fetched {
	out := make([]fetched, len(svcs))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, s := range svcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			b, err := e.Fetch(ctx, s)
			if err == nil {
				out[i].doc, err = spec.Parse(b)
			}
			out[i].err = err
		}()
	}
	wg.Wait()
	return out
}

func (e *Engine) reconcile(ctx context.Context, svc config.Service, f fetched, prev state.Service, known bool, live []gwv1.HTTPRoute, claims map[string]string) Result {
	r := Result{Service: svc.Name, Namespace: svc.Namespace, SpecErr: f.err}
	next := state.Service{Name: svc.Name, Namespace: svc.Namespace, Former: former(prev, svc.Namespace), Ops: prev.Ops}
	if f.err == nil {
		r.Warnings = append(r.Warnings, f.doc.Warnings...)
		ops := make([]expose.Operation, len(f.doc.Operations))
		for i, o := range f.doc.Operations {
			public := svc.Expose == config.ExposeAll
			if o.Expose != nil {
				public = *o.Expose
			}
			ops[i] = expose.Operation{Operation: o, Public: public}
		}
		var rep state.Report
		next.Ops, rep = state.Merge(prev.Ops, ops, e.Now(), state.Policy{Removal: svc.Removal, MaxPercent: *svc.MaxRemovalPercent, Settle: svc.Settle.Std()})
		r.Pending, r.Held = rep.Pending, rep.Held
	}

	for _, o := range next.Ops {
		if o.Next != nil {
			r.Settling = append(r.Settling, o.Method+" "+o.Path)
		}
	}

	// Also without a fresh document: the configuration may have changed, and
	// an exclusion must work while the service is down.
	eps, skipped := expose.Build(state.Operations(next.Ops), expose.Options{
		Exclude: svc.Exclude, ParamPatterns: svc.ParamPatterns, Preflight: *svc.Preflight, Strict: *svc.Strict,
		Timeout: route.Timeout(svc.Timeouts),
	})
	r.Skipped = skipped
	for _, ep := range append(route.Extra(svc.ExtraPaths), eps...) {
		if owner := claim(claims, svc, ep); owner != "" {
			r.Skipped = append(r.Skipped, expose.Skipped{
				Method: ep.Method, Template: ep.Template, Reason: "already routed to service " + owner,
			})
			continue
		}
		r.Endpoints = append(r.Endpoints, ep)
	}
	r.Routes = route.Build(svc, e.Instance, r.Endpoints, next.Ops, live)
	r.Routes = append(r.Routes, route.Deny(svc, e.Instance)...) // last: nothing is denied before it is published

	// The state goes first: if a later step fails, the next cycle still knows
	// when each operation went missing.
	if known || f.err == nil {
		if !known || !semantic.DeepEqual(prev, next) {
			if err := e.Cluster.SaveState(ctx, next); err != nil {
				r.Err = fmt.Errorf("save state: %w", err)
				return r
			}
		}
	}
	e.apply(ctx, r.Routes, live, &r)
	if r.Err == nil && len(next.Former) > 0 {
		next.Former = nil
		r.Err = e.Cluster.SaveState(ctx, next)
	}
	return r
}

// former returns the namespaces, other than the current one, that may still
// hold routes of the service.
func former(s state.Service, current string) []string {
	var out []string
	for _, ns := range append(slices.Clone(s.Former), s.Namespace) {
		if ns != "" && ns != current && !slices.Contains(out, ns) {
			out = append(out, ns)
		}
	}
	return out
}

// retire removes the routes of a service that left the configuration.
func (e *Engine) retire(ctx context.Context, rem config.Removal, s state.Service, live []gwv1.HTTPRoute, r *Result) {
	if s.RemovedSince == nil {
		t := e.Now().UTC().Truncate(time.Second)
		s.RemovedSince = &t
		if err := e.Cluster.SaveState(ctx, s); err != nil {
			r.Err = fmt.Errorf("save state: %w", err)
			return
		}
	}
	if !s.Pruned && !state.Due(*s.RemovedSince, e.Now(), rem) {
		for _, o := range s.Ops {
			if o.Public {
				r.Pending++
			}
		}
		r.Routes = live
		return
	}
	if e.apply(ctx, nil, live, r); r.Err == nil {
		r.Err = e.Cluster.DeleteState(ctx, s.Name)
	}
}

// apply writes only what differs. Deletions come last, so that a path moving
// between routes is never left out.
func (e *Engine) apply(ctx context.Context, want, live []gwv1.HTTPRoute, r *Result) {
	byName := map[string]gwv1.HTTPRoute{}
	before, after := map[string]bool{}, map[string]bool{}
	for _, l := range live {
		byName[l.Namespace+"/"+l.Name] = l
		for m := range route.Matches(l) {
			before[m] = true
		}
	}
	var errs []error
	incomplete := false
	for _, w := range want {
		for m := range route.Matches(w) {
			after[m] = true
		}
		k := w.Namespace + "/" + w.Name
		l, ok := byName[k]
		delete(byName, k)
		if ok && same(w, l) {
			why := rejected(l)
			if why != "" {
				r.Rejected = append(r.Rejected, why)
			}
			// A refused deny route may have lost its filter: write both again.
			if why == "" || !route.IsDeny(w) {
				continue
			}
		}
		r.Changed = true
		if err := e.Cluster.Apply(ctx, w); err != nil {
			errs = append(errs, fmt.Errorf("apply %s: %w", k, err))
			// A path may have moved here from a route about to go. Nothing
			// moves to a deny route: it must not hold back a revocation.
			incomplete = incomplete || !route.IsDeny(w)
		}
	}
	for _, k := range sortedKeys(byName) {
		if incomplete {
			break
		}
		r.Changed = true
		if err := e.Cluster.Delete(ctx, byName[k]); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", k, err))
		}
	}
	for m := range after {
		if !before[m] {
			r.Added = append(r.Added, m)
		}
	}
	for m := range before {
		if !after[m] {
			r.Dropped = append(r.Dropped, m)
		}
	}
	sort.Strings(r.Added)
	sort.Strings(r.Dropped)
	r.Err = errors.Join(errs...)
}

func same(want, live gwv1.HTTPRoute) bool {
	for k, v := range want.Labels {
		if live.Labels[k] != v {
			return false
		}
	}
	return want.Annotations[route.ContentAnnotation] == live.Annotations[route.ContentAnnotation] &&
		equality.Semantic.DeepEqual(want.Spec, live.Spec)
}

func rejected(r gwv1.HTTPRoute) string {
	for _, p := range r.Status.Parents {
		for _, c := range p.Conditions {
			if c.Status == "False" && (c.Type == "Accepted" || c.Type == "ResolvedRefs") {
				return fmt.Sprintf("%s: %s on gateway %s: %s", r.Name, c.Reason, p.ParentRef.Name, c.Message)
			}
		}
	}
	return ""
}

var params = regexp.MustCompile(`\{[^{}]*\}`)

// claim gives a path to the first service asking for it, per host and method.
// It returns the owner when that is another service.
func claim(claims map[string]string, svc config.Service, e expose.Endpoint) string {
	shape := params.ReplaceAllString(e.Template, "{}")
	keys := make([]string, len(svc.Hostnames))
	for i, h := range svc.Hostnames {
		keys[i] = h + " " + e.Method + " " + shape
		if o := claims[keys[i]]; o != "" && o != svc.Name {
			return o
		}
	}
	for _, k := range keys {
		claims[k] = svc.Name
	}
	return ""
}

// widerRoutes warns about routes of others that send a whole prefix to the
// same Service: private paths under it stay reachable through them.
func widerRoutes(svc config.Service, eps []expose.Endpoint, foreign []gwv1.HTTPRoute) []string {
	var out []string
	for _, f := range foreign {
		if !sharesHost(svc.Hostnames, f.Spec.Hostnames) {
			continue
		}
		for _, rule := range f.Spec.Rules {
			for _, p := range svc.DenyPrefixes {
				if hasPrefix(rule, p) {
					out = append(out, fmt.Sprintf("route %s/%s has the same prefix as denyPrefixes %s: the older of the two wins", f.Namespace, f.Name, p))
				}
			}
			if !sendsTo(rule, f.Namespace, svc) {
				continue
			}
			prefixes := []string{}
			if len(rule.Matches) == 0 {
				prefixes = append(prefixes, "/")
			}
			for _, m := range rule.Matches {
				if m.Path == nil || m.Path.Value == nil {
					prefixes = append(prefixes, "/")
				} else if m.Path.Type == nil || *m.Path.Type == gwv1.PathMatchPathPrefix {
					prefixes = append(prefixes, *m.Path.Value)
				}
			}
			for _, p := range prefixes {
				if under(p, eps) {
					out = append(out, fmt.Sprintf("route %s/%s already sends everything under %s to this service: private paths are reachable through it", f.Namespace, f.Name, p))
				}
			}
		}
	}
	return out
}

func hasPrefix(rule gwv1.HTTPRouteRule, prefix string) bool {
	for _, m := range rule.Matches {
		if m.Path != nil && m.Path.Value != nil && (m.Path.Type == nil || *m.Path.Type == gwv1.PathMatchPathPrefix) &&
			config.SamePrefix(*m.Path.Value, prefix) {
			return true
		}
	}
	return false
}

func under(prefix string, eps []expose.Endpoint) bool {
	p := strings.TrimSuffix(prefix, "/")
	for _, e := range eps {
		t := e.Template
		if e.Type != expose.Regex {
			t = e.Value
		}
		if t == p || strings.HasPrefix(t, p+"/") {
			return true
		}
	}
	return false
}

func sendsTo(rule gwv1.HTTPRouteRule, ns string, svc config.Service) bool {
	for _, b := range rule.BackendRefs {
		bns := ns
		if b.Namespace != nil {
			bns = string(*b.Namespace)
		}
		if string(b.Name) == svc.Service && bns == svc.Namespace {
			return true
		}
	}
	return false
}

func sharesHost(ours []string, theirs []gwv1.Hostname) bool {
	if len(theirs) == 0 {
		return true
	}
	names := make([]string, len(theirs))
	for i, h := range theirs {
		names[i] = string(h)
	}
	return config.HostsOverlap(ours, names)
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
