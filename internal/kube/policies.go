package kube

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"

	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/route"
)

var policies = map[string]schema.GroupVersionResource{
	route.SecurityKind: {Group: route.FilterGroup, Version: "v1alpha1", Resource: "securitypolicies"},
	route.TrafficKind:  {Group: route.FilterGroup, Version: "v1alpha1", Resource: "backendtrafficpolicies"},
}

// Policies lists the policies of this instance, and starts to watch them: one
// deleted by hand leaves its routes open until it is written again.
func (c *Cluster) Policies(ctx context.Context, ns string) ([]route.Object, error) {
	var out []route.Object
	for _, kind := range []string{route.SecurityKind, route.TrafficKind} {
		l, err := c.dyn.Resource(policies[kind]).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: c.owned().String()})
		switch {
		case apierrors.IsForbidden(err), apierrors.IsNotFound(err), meta.IsNoMatchError(err):
			return nil, errors.Join(engine.ErrNoPolicies, err)
		case err != nil:
			return nil, err
		}
		for i := range l.Items {
			out = append(out, object(&l.Items[i]))
		}
	}
	return out, c.watchPolicies(ns)
}

func object(u *unstructured.Unstructured) route.Object {
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	o := route.Object{Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName(), Labels: u.GetLabels(), Spec: spec, UID: string(u.GetUID())}
	o.Accepted, o.Refused = judged(u)
	return o
}

// judged reads the status. Every gateway has to agree on the current content.
func judged(u *unstructured.Unstructured) (accepted bool, refused string) {
	ancestors, _, _ := unstructured.NestedSlice(u.Object, "status", "ancestors")
	accepted = len(ancestors) > 0
	for _, a := range ancestors {
		m, _ := a.(map[string]any)
		conditions, _, _ := unstructured.NestedSlice(m, "conditions")
		ok := false
		for _, c := range conditions {
			c, _ := c.(map[string]any)
			if seen, _ := c["observedGeneration"].(int64); c["type"] != "Accepted" || seen < u.GetGeneration() {
				continue
			}
			ok = c["status"] == "True"
			if !ok {
				refused = fmt.Sprintf("%v: %v", c["reason"], c["message"])
			}
		}
		accepted = accepted && ok
	}
	return accepted, refused
}

// ApplyPolicy never says yes: the gateway has to look at it first.
func (c *Cluster) ApplyPolicy(ctx context.Context, o route.Object) (bool, error) {
	_, err := c.apply(ctx, policies[o.Kind], &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": route.PolicyVersion, "kind": o.Kind,
		"metadata": map[string]any{"name": o.Name, "namespace": o.Namespace, "labels": toAny(o.Labels)},
		"spec":     o.Spec,
	}})
	return false, err
}

func (c *Cluster) DeletePolicy(ctx context.Context, o route.Object) error {
	uid := types.UID(o.UID)
	err := c.dyn.Resource(policies[o.Kind]).Namespace(o.Namespace).Delete(ctx, o.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// GatewayPolicies lists the security policies that someone attached to a
// gateway. Ours replace them on the routes they are for.
func (c *Cluster) GatewayPolicies(ctx context.Context) ([]engine.GatewayPolicy, error) {
	l, err := c.dyn.Resource(policies[route.SecurityKind]).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: route.ManagedByLabel + "!=" + route.ManagedBy})
	if err != nil {
		return nil, err
	}
	var out []engine.GatewayPolicy
	for _, u := range l.Items {
		refs, _, _ := unstructured.NestedSlice(u.Object, "spec", "targetRefs")
		if one, ok, _ := unstructured.NestedMap(u.Object, "spec", "targetRef"); ok {
			refs = append(refs, one)
		}
		for _, r := range refs {
			if r, _ := r.(map[string]any); r["kind"] == "Gateway" {
				out = append(out, engine.GatewayPolicy{Namespace: u.GetNamespace(), Name: u.GetName(), Gateway: fmt.Sprint(r["name"])})
			}
		}
	}
	slices.SortFunc(out, func(a, b engine.GatewayPolicy) int {
		return strings.Compare(a.Namespace+"/"+a.Name+"/"+a.Gateway, b.Namespace+"/"+b.Name+"/"+b.Gateway)
	})
	return out, nil
}

// watchPolicies starts on first use. If the watch cannot work the next cycle
// still finds what it would have told.
func (c *Cluster) watchPolicies(ns string) error {
	w := c.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.policies[ns] {
		return nil
	}
	w.policies[ns] = true
	dyn := c.dynWatcher
	if dyn == nil {
		dyn = c.dyn
	}
	f := dynamicinformer.NewFilteredDynamicSharedInformerFactory(dyn, 0, ns, func(o *metav1.ListOptions) {
		o.LabelSelector = labels.Set(c.owned()).String()
	})
	for _, gvr := range policies {
		if _, err := f.ForResource(gvr).Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
			DeleteFunc: func(any) { w.changed() },
			UpdateFunc: func(a, b any) {
				if x, y := news(a), news(b); x != y {
					w.changed()
				}
			},
		}); err != nil {
			return err
		}
	}
	f.Start(w.forever)
	return nil
}

// news is what a cycle would act upon.
func news(obj any) string {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return ""
	}
	accepted, refused := judged(u)
	return fmt.Sprint(u.GetGeneration(), accepted, refused, u.GetLabels())
}
