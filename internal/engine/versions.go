package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/rollout"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

const (
	soon = 200 * time.Millisecond
	// After this long half way, soon becomes the normal interval.
	patience = 2 * time.Minute
	// gateDelay is for the proxies to get what the gateway has accepted:
	// nothing reports when they have.
	gateDelay = 2 * time.Second
	// settleDelay is the same, for routes to be deleted.
	settleDelay = 3 * time.Second
	// serviceDelay keeps an unused Service while proxies forget it.
	serviceDelay = time.Minute
	// quickFetch keeps a pod that does not answer from delaying the others.
	quickFetch = 3 * time.Second
)

// ErrNoCluster is returned by Pods when there is no cluster to ask.
var ErrNoCluster = errors.New("no cluster")

// Pods is what runs behind a service.
type Pods struct {
	// Target is the version the service is moving to.
	Target   string
	Versions []PodVersion
}

type PodVersion struct {
	ID    string
	Phase rollout.Phase
	// LabelKey is the pod label holding ID.
	LabelKey string
	// Addresses are the pods the document can be read from, best first.
	Addresses []string
	// Gated are the pods waiting for OpenGate.
	Gated []string

	ops      []spec.Operation
	known    bool
	warnings []string
	err      error
}

// VersionService is a Service created by EnsureService.
type VersionService struct{ Name, Service string }

// Memory is what is worth remembering between cycles.
type Memory struct {
	mu      sync.Mutex
	docs    map[string]document
	since   map[string]time.Time // when a condition began
	warned  map[string]string
	whole   map[string]fetched // by service, when versions are not known
	reports map[string]state.Report
	// services tells for which services some may have to be deleted.
	services map[string]bool
}

type document struct {
	*spec.Document
	at time.Time
}

func NewMemory() *Memory {
	return &Memory{docs: map[string]document{}, since: map[string]time.Time{}, warned: map[string]string{},
		whole: map[string]fetched{}, reports: map[string]state.Report{}, services: map[string]bool{}}
}

// lasting tells for how long a condition has held.
func (m *Memory) lasting(key string, holds bool, now time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !holds {
		delete(m.since, key)
		return 0
	}
	if _, ok := m.since[key]; !ok {
		m.since[key] = now
	}
	return now.Sub(m.since[key])
}

// readVersions finds the document of each version. Pods of one version agree,
// so any of them will do, also one that takes no traffic yet.
func (e *Engine) readVersions(ctx context.Context, svc config.Service, pods *Pods, prev state.Service, interval time.Duration) {
	if e.Quick {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, quickFetch)
		defer cancel()
	}
	m := e.Memory
	prefix := svc.Namespace + "/" + svc.Name + "/"
	current := map[string]bool{}
	var wg sync.WaitGroup
	for i := range pods.Versions {
		v := &pods.Versions[i]
		key := prefix + v.ID
		current[key] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.mu.Lock()
			doc, cached := m.docs[key]
			m.mu.Unlock()
			if !cached || e.Now().Sub(doc.at) > interval/2 {
				v.err = errors.New("no pod is running")
				for _, a := range v.Addresses[:min(len(v.Addresses), 2)] {
					var b []byte
					var d *spec.Document
					if b, v.err = e.FetchPod(ctx, svc, a); v.err == nil {
						d, v.err = spec.Parse(b)
					}
					if v.err == nil {
						doc, cached = document{d, e.Now()}, true
						m.mu.Lock()
						m.docs[key] = doc
						m.mu.Unlock()
						break
					}
				}
			}
			if cached {
				v.ops, v.warnings, v.known = doc.Operations, doc.Warnings, true
				return
			}
			old, ok := prev.Versions[v.ID]
			if !ok && prev.Version == v.ID {
				old, ok = prev.Ops, true
			}
			for _, o := range old {
				if o.MissingSince == nil {
					v.ops = append(v.ops, state.Operations([]state.Op{o})[0].Operation)
				}
			}
			v.known = ok
		}()
	}
	wg.Wait()
	m.mu.Lock()
	for k := range m.docs {
		if strings.HasPrefix(k, prefix) && !current[k] {
			delete(m.docs, k)
		}
	}
	m.mu.Unlock()
}

// byVersion places each endpoint on the versions that have it.
func (e *Engine) byVersion(cfg *config.Config, acc *access, pods *Pods, prev state.Service, next *state.Service, r *Result) []rollout.Placed {
	svc := acc.svc
	in := rollout.Input{Target: pods.Target, Options: acc.options()}
	declared := map[string][]state.Op{}
	var refused []expose.Skipped
	var names []string
	coming := false // a version whose document is still to be read
	var activeOps, hidden []expose.Operation
	active, unread := 0, false
	seen := map[string]bool{}
	ordered := slices.Clone(pods.Versions)
	slices.SortStableFunc(ordered, func(a, b PodVersion) int { // the target speaks first
		return map[bool]int{true: -1}[a.ID == pods.Target] - map[bool]int{true: -1}[b.ID == pods.Target]
	})
	for _, v := range ordered {
		names = append(names, v.ID+" "+[]string{"starting", "active", "leaving"}[v.Phase])
		if v.err != nil && v.Phase != rollout.Leaving {
			switch {
			case v.Phase == rollout.Active:
				r.SpecErr = errors.Join(r.SpecErr, fmt.Errorf("version %s: %w", v.ID, v.err))
			case !v.known && len(v.Addresses) > 0:
				unread = true
			}
		}
		if v.ID == pods.Target {
			r.Warnings = append(r.Warnings, v.warnings...)
			r.Warnings = append(r.Warnings, ignored(cfg, svc, v.ops)...)
		}
		if !v.known {
			coming = coming || v.Phase == rollout.Starting
			if v.Phase == rollout.Active {
				r.Warnings = append(r.Warnings, "version "+v.ID+" has no usable document: nothing new is published from it")
			}
			continue
		}
		says := published(svc, v.ops)
		declared[v.ID] = state.From(says)
		ops, not := acc.decide(says)
		if v.Phase == rollout.Active {
			for _, s := range not {
				if !slices.Contains(refused, s) {
					refused = append(refused, s)
				}
			}
		}
		in.Versions = append(in.Versions, rollout.Version{ID: v.ID, Phase: v.Phase, Ops: ops})
		for i, o := range ops {
			if !o.Public {
				hidden = append(hidden, o)
			}
			if k := o.Method + " " + o.Path; v.Phase == rollout.Active && !seen[k] {
				seen[k] = true
				activeOps = append(activeOps, says[i])
			}
		}
		if v.Phase == rollout.Active {
			active++
		}
	}
	if coming {
		// It may take endpoints away: have the way to the others ready.
		for _, v := range pods.Versions {
			if v.Phase == rollout.Active {
				r.early = append(r.early, v)
			}
		}
	}
	if len(pods.Versions) > 1 {
		r.Rollout = fmt.Sprintf("to %s: %s", pods.Target, strings.Join(names, ", "))
	}
	if unread && e.Memory.lasting(svc.Name+" unread", true, e.Now()) < patience {
		r.Again = soon // it may answer any moment, and its first traffic is near
	} else if !unread {
		e.Memory.lasting(svc.Name+" unread", false, e.Now())
	}

	if active == 0 {
		// Nobody to send traffic to: the routes wait. What a starting version
		// hides counts already.
		next.Version, next.Versions = prev.Version, prev.Versions
		if r.SpecErr == nil {
			r.SpecErr = errors.New("no pod is ready")
		}
		opt := in.Options
		opt.Private = hidden
		return everywhere(next.Ops, acc, opt, r)
	}

	rem := svc.Removal
	if rem.Policy == config.RemovalDrain {
		rem.Policy = config.RemovalImmediate // once no pod has it any more
	}
	var rep state.Report
	next.Ops, rep = state.Merge(prev.Ops, activeOps, e.Now(), state.Policy{Removal: rem, MaxPercent: *svc.MaxRemovalPercent, Settle: -1})
	r.Pending, r.Held = rep.Pending, rep.Held
	known, _ := acc.decide(state.Operations(next.Ops))
	for _, o := range known {
		if !seen[o.Method+" "+o.Path] {
			in.Lingering = append(in.Lingering, o)
		}
	}
	if svc.Removal.Policy == config.RemovalImmediate {
		in.Immediate = !e.tooMany(in, activeOps, *svc.MaxRemovalPercent)
		r.Held = r.Held || !in.Immediate
	}
	if len(in.Versions) == 1 {
		next.Version = in.Versions[0].ID
	} else {
		next.Versions = map[string][]state.Op{}
		for _, v := range in.Versions {
			next.Versions[v.ID] = declared[v.ID]
		}
	}
	placed, skipped := rollout.Compute(in)
	r.Skipped = append(refused, skipped...)
	return placed
}

// tooMany applies maxRemovalPercent to what the target would close at once.
func (e *Engine) tooMany(in rollout.Input, ops []expose.Operation, maxPercent int) bool {
	has := map[string]bool{}
	for _, v := range in.Versions {
		if v.ID == in.Target {
			for _, o := range v.Ops {
				has[o.Method+" "+expose.Shape(o.Path)] = true
			}
		}
	}
	public, gone := 0, 0
	for _, o := range ops {
		if o.Public {
			public++
			if !has[o.Method+" "+expose.Shape(o.Path)] {
				gone++
			}
		}
	}
	return state.TooMany(gone, public, maxPercent)
}

// arrange groups the endpoints by destination and policy, and builds the
// routes. An endpoint leaves its old route only when the gateway has taken in
// the new one, and enters a route only when the policies of that are in
// force. It returns true while something is on its way.
func (e *Engine) arrange(ctx context.Context, svc config.Service, placed []rollout.Placed, pods *Pods, ops []state.Op, live []gwv1.HTTPRoute, arm *armory, r *Result) bool {
	kept := map[string]bool{}
	for _, ep := range r.Endpoints { // without those another service owns
		kept[route.Key(ep)] = true
	}
	at := map[string]map[string]bool{} // group -> endpoint -> taken in
	shapes, methods := map[string]map[string]bool{}, map[string]map[string]bool{}
	about := map[string]route.Group{"": {}}
	byName := map[string]gwv1.HTTPRoute{}
	for _, l := range live {
		if l.Namespace != svc.Namespace || route.IsDeny(l) {
			continue
		}
		byName[l.Name] = l
		group := route.LiveGroup(l)
		g := group.Key()
		about[g] = group
		if at[g] == nil {
			at[g], shapes[g], methods[g] = map[string]bool{}, map[string]bool{}, map[string]bool{}
		}
		if len(route.Holds(l)) > 0 { // not emptied
			for _, s := range route.Shapes(l) {
				shapes[g][s] = true
			}
		}
		ok := route.Accepted(l)
		for _, k := range route.Holds(l) {
			at[g][k] = at[g][k] || ok
			method, _, _ := strings.Cut(k, " ")
			methods[g][method] = true
		}
	}
	byID := map[string]PodVersion{}
	if pods != nil {
		for _, v := range pods.Versions {
			byID[v.ID] = v
		}
	}
	serving := map[string]bool{}
	available := func(g string) bool {
		if ok, done := serving[g]; done || len(about[g].Versions) == 0 {
			return ok || len(about[g].Versions) == 0
		}
		all := true
		for _, id := range about[g].Versions {
			ok, err := e.Cluster.EnsureService(ctx, svc, byID[id])
			if err != nil {
				r.Err = errors.Join(r.Err, fmt.Errorf("service for version %s: %w", id, err))
			}
			all = all && ok && err == nil
		}
		serving[g] = all
		return all
	}

	for _, v := range r.early {
		if _, err := e.Cluster.EnsureService(ctx, svc, v); err != nil {
			r.Err = errors.Join(r.Err, fmt.Errorf("service for version %s: %w", v.ID, err))
		}
	}

	groups := map[string]map[string]expose.Endpoint{}
	put := func(g string, ep expose.Endpoint) {
		if groups[g] == nil {
			groups[g] = map[string]expose.Endpoint{}
		}
		groups[g][route.Key(ep)] = ep
	}
	active := func(g string) bool { // some pod can answer
		vs := about[g].Versions
		return len(vs) == 0 || slices.ContainsFunc(vs, func(id string) bool { return byID[id].Phase == rollout.Active })
	}
	waiting := false
	old := sortedKeys(at)
	parked := map[string]route.Group{}
	for _, p := range placed {
		k := route.Key(p.Endpoint)
		if !kept[k] {
			continue
		}
		group := route.GroupOf(p.Versions, p.Policy)
		g, id := group.Key(), group.Policy()
		policies := arm.ready(ctx, p.Policy)
		if !policies.ready {
			r.arming = true
			park := route.ParkOf(p.Policy)
			parked[park.Key()] = park
		}
		// The route of a lasting counter gets other policies in place. Until
		// they are ready it keeps those it has.
		stricter := func(was string) bool { // nobody may stay in by the old rules for good
			return policies.refused != "" && was != p.Policy.Auth && policy.Tighter(p.Policy.Auth, was)
		}
		_, there := at[g][k]
		if now, exists := about[g]; !exists || now.Policy() == id || policies.ready {
			about[g] = group
		} else {
			there = there && !stricter(now.Auth)
		}
		// Where it already is it stays: addresses are known from another
		// watch, which may be ahead of the pods.
		if policies.ready && available(g) || there {
			put(g, p.Endpoint)
			if at[g][k] {
				continue
			}
		}
		waiting = true
		somewhere := slices.ContainsFunc(old, func(h string) bool { _, there := at[h][k]; return there })
		for _, h := range old {
			if h == g {
				continue
			}
			if stricter(about[h].Auth) {
				continue
			}
			if _, there := at[h][k]; !there {
				// The expression may have changed on the way. The old route
				// then gets the new one, if its pods can answer.
				fits := p.Anywhere || len(about[h].Versions) > 0 && !slices.ContainsFunc(about[h].Versions, func(id string) bool {
					return byID[id].Phase == rollout.Active && !slices.Contains(p.Versions, id)
				})
				// Never under rules that ask less than its own, or do not count:
				// better a short gap. And only if it is nowhere else, or two
				// routes would hand each other their endpoints for ever.
				was := about[h]
				if somewhere || was.LimitID == "" && group.LimitID != "" || was.Policy() != id && !policy.Tighter(was.Auth, p.Policy.Auth) {
					continue
				}
				if !fits || !methods[h][p.Method] || !shapes[h][expose.Shape(p.Template)] {
					continue
				}
			}
			// An old route that leads nowhere is not worth keeping.
			if active(h) {
				put(h, p.Endpoint)
			}
		}
		if p.Anywhere && policies.ready { // as good as its place, for now
			all := route.GroupOf(nil, p.Policy)
			about[all.Key()] = all
			put(all.Key(), p.Endpoint)
		}
	}
	for _, g := range slices.Sorted(maps.Keys(groups)) {
		eps := slices.Collect(maps.Values(groups[g]))
		expose.Sort(eps)
		r.Routes = append(r.Routes, route.Build(svc, e.Instance, about[g], eps, ops, byName)...)
	}
	for _, g := range slices.Sorted(maps.Keys(parked)) {
		if len(groups[g]) == 0 {
			r.Routes = append(r.Routes, route.Park(svc, e.Instance, parked[g]))
		}
	}
	return waiting
}

// finish cleans up and opens the gates, once the routes are in place.
func (e *Engine) finish(ctx context.Context, svc config.Service, pods *Pods, live []gwv1.HTTPRoute, waiting bool, r *Result) {
	now := e.Now()
	again := func(d time.Duration) {
		if r.Again == 0 || d < r.Again {
			r.Again = d
		}
	}
	half := waiting && pods != nil || r.arming
	if held := e.Memory.lasting(svc.Name+" half way", half, now); half && held < patience {
		again(soon)
	}
	used := map[string]bool{}
	for _, l := range append(slices.Clone(live), r.Routes...) {
		for _, v := range route.Versions(l) {
			used[route.ServiceName(svc.Name, v)] = true
		}
	}
	for _, v := range r.early {
		used[route.ServiceName(svc.Name, v.ID)] = true
	}
	key := svc.Namespace + "/" + svc.Name
	if len(used) > 0 {
		e.Memory.services[key] = true
	}
	if pods == nil {
		if e.Memory.services[key] { // versions were known until now
			_ = e.dropServices(ctx, svc.Namespace, svc.Name, used, serviceDelay) // may have lost the permission
		}
		return
	}
	if err := e.dropServices(ctx, svc.Namespace, svc.Name, used, serviceDelay); err != nil {
		r.Err = errors.Join(r.Err, err)
	}

	calm := e.Memory.lasting(svc.Name+" calm", !r.moving && !waiting && r.Err == nil && len(r.Rejected) == 0, now)
	for _, v := range pods.Versions {
		r.Gated += len(v.Gated)
		if len(v.Gated) == 0 {
			continue
		}
		if !*svc.Rollout.ReadinessGate {
			r.Warnings = append(r.Warnings, "pods have our readiness gate but rollout.readinessGate is off: they will never be ready")
			continue
		}
		why := ""
		switch {
		case !v.known && v.err != nil:
			why = "document not usable: " + v.err.Error()
		case len(r.Rejected) > 0:
			why = "the gateway refused a route or a policy: " + r.Rejected[0]
		case r.Err != nil:
			why = "routes not written: " + r.Err.Error()
		}
		for _, pod := range v.Gated {
			if why == "" && calm >= gateDelay {
				if err := e.Cluster.OpenGate(ctx, svc.Namespace, pod); err != nil {
					r.Err = errors.Join(r.Err, fmt.Errorf("open the gate of pod %s: %w", pod, err))
				}
				continue
			}
			again(soon)
			// Not at once: an application takes a moment to start.
			key := svc.Namespace + "/" + pod
			if e.Memory.lasting(key+" stuck", why != "", now) > 20*time.Second && e.Memory.warned[key] != why {
				e.Memory.warned[key] = why
				_ = e.Cluster.Tell(ctx, svc.Namespace, pod, why) // only information
			}
		}
	}
	if r.Gated > 0 && e.Memory.lasting(svc.Name+" gated", true, now) > patience {
		r.Again = 0
	} else if r.Gated == 0 {
		e.Memory.lasting(svc.Name+" gated", false, now)
	}
}

// dropServices deletes the Services of versions not used for long enough.
func (e *Engine) dropServices(ctx context.Context, ns, service string, used map[string]bool, after time.Duration) error {
	all, err := e.Cluster.VersionServices(ctx, ns)
	if err != nil {
		if after == 0 {
			return nil // nothing was created without this permission
		}
		return fmt.Errorf("list services: %w", err)
	}
	var errs []error
	for _, s := range all {
		if s.Service != service {
			continue
		}
		key := ns + "/" + s.Name + " unused"
		if idle := e.Memory.lasting(key, !used[s.Name], e.Now()); !used[s.Name] && idle >= after {
			if err := e.Cluster.DeleteService(ctx, ns, s.Name); err != nil {
				errs = append(errs, fmt.Errorf("delete service %s: %w", s.Name, err))
				continue
			}
			e.Memory.lasting(key, false, e.Now())
		}
	}
	return errors.Join(errs...)
}
