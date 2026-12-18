// Package route turns endpoints into HTTPRoute objects.
package route

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedBy      = "openapi-autoroute"
	InstanceLabel  = "autoroute.twoojoo.github.io/instance"
	ServiceLabel   = "autoroute.twoojoo.github.io/service"
	// ContentAnnotation records what a route holds: it keeps paths on the same
	// route across updates, and rebuilds the state if that is lost.
	ContentAnnotation = "autoroute.twoojoo.github.io/content"

	// The Envoy Gateway resource that makes a rule answer by itself: Gateway
	// API has nothing for it.
	FilterGroup = "gateway.envoyproxy.io"
	FilterKind  = "HTTPRouteFilter"

	matchesPerRule  = 64
	matchesPerRoute = 128
)

type content struct {
	Templates []string   `json:"templates"`
	Ops       []state.Op `json:"ops,omitempty"`
}

// Labels identifies the objects of one instance of the controller.
func Labels(instance, service string) map[string]string {
	return map[string]string{ManagedByLabel: ManagedBy, InstanceLabel: instance, ServiceLabel: service}
}

// Extra converts the extraPaths of the configuration.
func Extra(paths []config.ExtraPath) []expose.Endpoint {
	var out []expose.Endpoint
	for _, p := range paths {
		out = append(out, expose.Endpoint{Template: "extra:" + p.Type + ":" + p.Value, Type: p.Type, Value: p.Value, Timeout: Timeout(p.Timeouts)})
	}
	return out
}

// Timeout is the request timeout, empty when not set.
func Timeout(t config.Timeouts) string {
	if t.Request == nil {
		return ""
	}
	return string(*t.Request)
}

// Build spreads the endpoints over as many routes as the Gateway API limits
// require. A path stays on the route it already is on: moving it would leave
// it unrouted between the two updates.
func Build(svc config.Service, instance string, eps []expose.Endpoint, ops []state.Op, live []gwv1.HTTPRoute) []gwv1.HTTPRoute {
	units := map[string][]expose.Endpoint{}
	for _, e := range eps {
		units[e.Template] = append(units[e.Template], e)
	}
	templates := make([]string, 0, len(units))
	for t := range units {
		templates = append(templates, t)
	}
	sort.Strings(templates)

	shard := map[string]int{}
	load := map[int]int{}
	place := func(t string, n int) bool {
		if load[n]+len(units[t]) > matchesPerRoute {
			return false
		}
		shard[t] = n
		load[n] += len(units[t])
		return true
	}
	for n := range len(live) + 1 {
		for _, l := range live {
			if l.Namespace != svc.Namespace || l.Name != Name(svc.Name, n) {
				continue
			}
			for _, t := range read(l).Templates {
				if _, done := shard[t]; !done && len(units[t]) > 0 {
					place(t, n)
				}
			}
		}
	}
	for _, t := range templates {
		if _, done := shard[t]; done {
			continue
		}
		for n := 0; !place(t, n); n++ {
		}
	}

	byShard := map[int][]string{}
	for _, t := range templates {
		byShard[shard[t]] = append(byShard[shard[t]], t)
	}
	opsOf := map[string][]state.Op{}
	for _, o := range ops {
		if o.Public {
			o.MissingSince, o.Next = nil, nil
			opsOf[o.Path] = append(opsOf[o.Path], o)
		}
	}
	var out []gwv1.HTTPRoute
	for n, ts := range byShard {
		c := content{Templates: ts}
		var placed []expose.Endpoint
		for _, t := range ts {
			placed = append(placed, units[t]...)
			c.Ops = append(c.Ops, opsOf[t]...)
		}
		out = append(out, build(svc, instance, n, placed, c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func Name(service string, n int) string { return fmt.Sprintf("autoroute-%s-%d", service, n) }

// DenyName is the name of the route, and of its filter, for denyPrefixes.
func DenyName(service string) string { return "autoroute-" + service + "-deny" }

// Deny builds the route that answers 404 under denyPrefixes. Published paths
// win over it, being exact or regular expression matches, and so do longer
// prefixes. The filter it refers to is written together with the route.
func Deny(svc config.Service, instance string) []gwv1.HTTPRoute {
	if len(svc.DenyPrefixes) == 0 {
		return nil
	}
	var denied []expose.Endpoint
	for _, p := range svc.DenyPrefixes {
		denied = append(denied, expose.Endpoint{Type: expose.Prefix, Value: p})
	}
	r := build(svc, instance, 0, denied, content{})
	r.Name = DenyName(svc.Name)
	for i := range r.Spec.Rules {
		r.Spec.Rules[i].BackendRefs = nil
		r.Spec.Rules[i].Filters = []gwv1.HTTPRouteFilter{{
			Type: gwv1.HTTPRouteFilterExtensionRef,
			ExtensionRef: &gwv1.LocalObjectReference{
				Group: FilterGroup, Kind: FilterKind, Name: gwv1.ObjectName(r.Name),
			},
		}}
	}
	return []gwv1.HTTPRoute{r}
}

// IsDeny tells whether a route was built by Deny.
func IsDeny(r gwv1.HTTPRoute) bool { return r.Name == DenyName(r.Labels[ServiceLabel]) }

func build(svc config.Service, instance string, n int, eps []expose.Endpoint, c content) gwv1.HTTPRoute {
	raw, _ := json.Marshal(c)
	r := gwv1.HTTPRoute{
		TypeMeta: metav1.TypeMeta{APIVersion: gwv1.GroupVersion.String(), Kind: "HTTPRoute"},
		ObjectMeta: metav1.ObjectMeta{
			Name: Name(svc.Name, n), Namespace: svc.Namespace,
			Labels:      Labels(instance, svc.Name),
			Annotations: map[string]string{ContentAnnotation: string(raw)},
		},
	}
	// Defaulted fields are spelled out so that a live route compares equal.
	for _, p := range svc.ParentRefs {
		ref := gwv1.ParentReference{
			Group: ptr(gwv1.Group(gwv1.GroupName)), Kind: ptr(gwv1.Kind("Gateway")), Name: gwv1.ObjectName(p.Name),
		}
		if p.Namespace != "" {
			ref.Namespace = ptr(gwv1.Namespace(p.Namespace))
		}
		if p.SectionName != "" {
			ref.SectionName = ptr(gwv1.SectionName(p.SectionName))
		}
		r.Spec.ParentRefs = append(r.Spec.ParentRefs, ref)
	}
	for _, h := range svc.Hostnames {
		r.Spec.Hostnames = append(r.Spec.Hostnames, gwv1.Hostname(h))
	}
	backend := gwv1.HTTPBackendRef{BackendRef: gwv1.BackendRef{
		BackendObjectReference: gwv1.BackendObjectReference{
			Group: ptr(gwv1.Group("")), Kind: ptr(gwv1.Kind("Service")),
			Name: gwv1.ObjectName(svc.Service), Port: ptr(gwv1.PortNumber(svc.Port)),
		},
		Weight: ptr(int32(1)),
	}}
	byTimeout := map[string][]gwv1.HTTPRouteMatch{}
	for _, e := range eps {
		byTimeout[e.Timeout] = append(byTimeout[e.Timeout], toMatch(e))
	}
	for _, t := range slices.Sorted(maps.Keys(byTimeout)) {
		for matches := range slices.Chunk(byTimeout[t], matchesPerRule) {
			rule := gwv1.HTTPRouteRule{Matches: matches, BackendRefs: []gwv1.HTTPBackendRef{backend}}
			if t != "" {
				rule.Timeouts = &gwv1.HTTPRouteTimeouts{Request: ptr(gwv1.Duration(t))}
			}
			r.Spec.Rules = append(r.Spec.Rules, rule)
		}
	}
	return r
}

func toMatch(e expose.Endpoint) gwv1.HTTPRouteMatch {
	m := gwv1.HTTPRouteMatch{Path: &gwv1.HTTPPathMatch{Type: ptr(gwv1.PathMatchType(e.Type)), Value: ptr(e.Value)}}
	if e.Method != "" {
		m.Method = ptr(gwv1.HTTPMethod(e.Method))
	}
	return m
}

func read(r gwv1.HTTPRoute) content {
	var c content
	_ = json.Unmarshal([]byte(r.Annotations[ContentAnnotation]), &c)
	return c
}

// Recover rebuilds the known operations of a service from its routes.
func Recover(routes []gwv1.HTTPRoute) []state.Op {
	var ops []state.Op
	for _, r := range routes {
		ops = append(ops, read(r).Ops...)
	}
	state.Sort(ops)
	return ops
}

// Matches lists "METHOD value" for every match, to describe a change.
func Matches(r gwv1.HTTPRoute) map[string]bool {
	out := map[string]bool{}
	for _, rule := range r.Spec.Rules {
		for _, m := range rule.Matches {
			method, value := "*", "/"
			if IsDeny(r) {
				method = "404"
			}
			if m.Method != nil {
				method = string(*m.Method)
			}
			if m.Path != nil && m.Path.Value != nil {
				value = *m.Path.Value
			}
			out[method+" "+value] = true
		}
	}
	return out
}

func ptr[T any](v T) *T { return &v }
