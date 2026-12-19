package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// ErrNoPolicies means that policies cannot exist here, for lack of permissions
// or of Envoy Gateway.
var ErrNoPolicies = errors.New("policies are not available: they need Envoy Gateway, and permissions on its SecurityPolicy and BackendTrafficPolicy")

// GatewayPolicy is a security policy for a whole gateway.
type GatewayPolicy struct{ Namespace, Name, Gateway string }

// above looks for policies that ours would replace, if there are any.
func (e *Engine) above(ctx context.Context, cfg *config.Config) ([]GatewayPolicy, error) {
	if !*cfg.ConflictCheck || !slices.ContainsFunc(cfg.Services, func(s config.Service) bool { return *s.Auth.Enabled || s.CORS != nil }) {
		return nil, nil
	}
	return e.Cluster.GatewayPolicies(ctx)
}

func replaced(svc config.Service, ours []route.Object, above []GatewayPolicy, err error) []string {
	if !slices.ContainsFunc(ours, func(o route.Object) bool { return o.Kind == route.SecurityKind }) {
		return nil
	}
	if err != nil {
		return []string{"check for policies on the gateway failed: " + err.Error()}
	}
	var out []string
	for _, p := range above {
		if slices.ContainsFunc(svc.ParentRefs, func(r config.ParentRef) bool {
			return r.Name == p.Gateway && cmp.Or(r.Namespace, svc.Namespace) == p.Namespace
		}) {
			out = append(out, fmt.Sprintf("SecurityPolicy %s/%s on gateway %s does not apply to the endpoints that have a policy of ours", p.Namespace, p.Name, p.Gateway))
		}
	}
	return out
}

// access adds the policies of a service to its operations.
type access struct {
	*policy.Resolver
	svc   config.Service
	known map[[2]string]bool // answers of policy.Tighter, which are slow
}

func newAccess(cfg *config.Config, svc config.Service) *access {
	return &access{Resolver: policy.New(cfg, svc), svc: svc, known: map[[2]string]bool{}}
}

func (a *access) tighter(x, y string) bool {
	if x == y || y == "" {
		return true
	}
	k := [2]string{x, y}
	v, ok := a.known[k]
	if !ok {
		v = policy.Tighter(x, y)
		a.known[k] = v
	}
	return v
}

// loosens is for documents that may come from old and new pods in turn.
func (a *access) loosens(old, fresh spec.Operation) bool {
	now, err := a.Resolve(fresh)
	if err != nil {
		return false // it closes
	}
	was, err := a.Resolve(old)
	return err != nil || !a.tighter(now.Auth, was.Auth)
}

// decide gives each operation its policy. What cannot have the one it asks
// for becomes private, and is returned.
func (a *access) decide(ops []expose.Operation) ([]expose.Operation, []expose.Skipped) {
	var skipped []expose.Skipped
	out := slices.Clone(ops)
	for i, o := range out {
		if !o.Public || expose.Excluded(a.svc.Exclude, o.Path) || !a.svc.Policies() && o.Access == nil {
			continue
		}
		p, err := a.Resolve(o.Operation)
		if err != nil {
			out[i].Public = false
			skipped = append(skipped, expose.Skipped{Method: o.Method, Template: o.Path, Reason: err.Error()})
			continue
		}
		out[i].Policy = p
	}
	return out, skipped
}

func (a *access) options() expose.Options {
	svc := a.svc
	return expose.Options{
		Exclude: svc.Exclude, ParamPatterns: svc.ParamPatterns, Preflight: *svc.Preflight, Strict: *svc.Strict,
		Timeout: route.Timeout(svc.Timeouts), Fences: a.Fences(), PreflightPolicy: a.Preflight(), Tighter: a.tighter,
	}
}

// armory is the policies of one service, in the cluster and wanted.
type armory struct {
	e    *Engine
	svc  config.Service
	live map[string]route.Object
	want map[string]route.Object
	done map[string]verdict // by route.Group.Policy
	r    *Result
}

type verdict struct {
	ready   bool
	refused string
}

// policies reads the policies in a namespace, once per cycle.
func (e *Engine) policies(ctx context.Context, ns string) ([]route.Object, error) {
	if l, ok := e.listed[ns]; ok {
		return l, nil
	}
	l, err := e.Cluster.Policies(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list the policies of Envoy Gateway in %s: %w", ns, err)
	}
	if e.listed == nil {
		e.listed = map[string][]route.Object{}
	}
	e.listed[ns] = l
	return l, nil
}

func (e *Engine) arm(ctx context.Context, svc config.Service, needed, wanted bool, r *Result) *armory {
	// Wanting none, a failure to see them is only a matter of cleaning up.
	a := &armory{e: e, svc: svc, live: map[string]route.Object{}, want: map[string]route.Object{}, done: map[string]verdict{}, r: r}
	if !needed {
		return a
	}
	all, err := e.policies(ctx, svc.Namespace)
	if err != nil && wanted {
		r.Err = errors.Join(r.Err, err)
	}
	for _, o := range all {
		if o.Labels[route.ServiceLabel] == svc.Name {
			a.live[o.ID()] = o
		}
	}
	return a
}

// ready writes the policies an endpoint needs and tells whether the gateway
// has taken them in. Until then no new endpoint may count on them.
func (a *armory) ready(ctx context.Context, p expose.Policy) verdict {
	id := route.GroupOf(nil, p).Policy()
	if id == "" {
		return verdict{ready: true}
	}
	if v, ok := a.done[id]; ok {
		return v
	}
	v := verdict{ready: true}
	for _, o := range route.Policies(a.svc, a.e.Instance, p) {
		if _, ok := a.want[o.ID()]; !ok {
			a.want[o.ID()] = o
			a.r.Policies = append(a.r.Policies, o)
		}
		live, ok := a.live[o.ID()]
		if !ok || !o.Same(live) {
			at := fmt.Sprintf("%s %s/%s", o.Kind, o.Namespace, o.Name)
			accepted, err := a.e.Cluster.ApplyPolicy(ctx, o)
			if err != nil {
				a.r.Err = errors.Join(a.r.Err, fmt.Errorf("apply %s: %w", at, err))
			}
			a.r.Changed, a.r.moving = true, true
			v.ready = v.ready && accepted && err == nil
			continue
		}
		v.ready = v.ready && live.Accepted
		if live.Refused != "" {
			why := o.Kind + " " + o.Name + ": " + live.Refused
			v.refused = why
			a.r.Rejected = append(a.r.Rejected, why)
			a.r.Refused++
		}
	}
	a.done[id] = v
	return v
}

// dropPolicies deletes what no route has used for long enough. Until a route
// is gone it needs its policy, or it would be open.
func (e *Engine) dropPolicies(ctx context.Context, ns, service string, routes []gwv1.HTTPRoute, want []route.Object, r *Result) (left bool) {
	all, err := e.policies(ctx, ns)
	if errors.Is(err, ErrNoPolicies) && len(want) == 0 {
		// Without routes they do nothing. The permission went away with the
		// last configured policy.
		r.Warnings = append(r.Warnings, fmt.Sprintf("policies no longer needed may be left in %s, to be deleted by hand: %v", ns, err))
		return false
	}
	if err != nil {
		r.Err = errors.Join(r.Err, err)
		return true
	}
	for _, o := range all {
		if o.Labels[route.ServiceLabel] != service {
			continue
		}
		used := slices.ContainsFunc(want, func(w route.Object) bool { return w.Namespace == ns && w.ID() == o.ID() }) ||
			slices.ContainsFunc(routes, func(l gwv1.HTTPRoute) bool { return l.Namespace == ns && o.Used(l) })
		key := ns + "/" + o.ID() + " unused"
		if idle := e.Memory.lasting(key, !used, e.Now()); used || idle < settleDelay {
			left = true
			if !used && (r.Again == 0 || soon < r.Again) {
				r.Again = soon
			}
			continue
		}
		if err := e.Cluster.DeletePolicy(ctx, o); err != nil {
			r.Err = errors.Join(r.Err, fmt.Errorf("delete %s %s/%s: %w", o.Kind, ns, o.Name, err))
			left = true
			continue
		}
		e.Memory.lasting(key, false, e.Now())
	}
	return left
}

// needsPolicies tells whether there is any reason to look at policies at all.
func needsPolicies(wanted bool, live []gwv1.HTTPRoute, recorded bool) bool {
	return recorded || wanted || slices.ContainsFunc(live, func(l gwv1.HTTPRoute) bool { return route.LiveGroup(l).Policy() != "" })
}

// ignored warns once about a document that asks for what is switched off.
func ignored(cfg *config.Config, svc config.Service, ops []spec.Operation) []string {
	if len(cfg.Auth) == 0 || *svc.Auth.Enabled {
		return nil
	}
	var names []string
	for _, o := range ops {
		if o.Access != nil && !o.Access.Direct && len(o.Access.Any) > 0 {
			names = append(names, o.Method+" "+o.Path)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("auth.enabled is off: the security of %d operations is not enforced here, such as %s", len(names), strings.Join(names[:1], ""))}
}
