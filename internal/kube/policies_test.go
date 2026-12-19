package kube

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	dynfake "k8s.io/client-go/dynamic/fake"

	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/route"
)

func securityPolicy(ns, name string, labels map[string]string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": route.PolicyVersion, "kind": route.SecurityKind,
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": toAny(labels), "generation": int64(2)},
		"spec":     spec,
	}}
}

func TestPolicies(t *testing.T) {
	ctx := context.Background()
	mine := route.Labels("one", "a")
	c := cluster(t,
		securityPolicy("shop", "mine", mine, map[string]any{"x": "y"}),
		securityPolicy("shop", "by-hand", nil, map[string]any{"targetRefs": []any{map[string]any{"kind": "Gateway", "name": "public"}}}),
		securityPolicy("shop", "for-a-route", nil, map[string]any{"targetRefs": []any{map[string]any{"kind": "HTTPRoute", "name": "r"}}}))
	defer close(c.watch.forever)

	ps, err := c.Policies(ctx, "shop")
	if err != nil || len(ps) != 1 || ps[0].Name != "mine" || ps[0].Spec["x"] != "y" || ps[0].Accepted {
		t.Fatalf("%+v %v", ps, err)
	}
	above, err := c.GatewayPolicies(ctx)
	if err != nil || len(above) != 1 || above[0] != (engine.GatewayPolicy{Namespace: "shop", Name: "by-hand", Gateway: "public"}) {
		t.Errorf("on gateways: %v %v", above, err)
	}
	if _, err := c.ApplyPolicy(ctx, route.Object{Kind: route.SecurityKind, Namespace: "shop", Name: "by-hand", Labels: mine}); err == nil || !strings.Contains(err.Error(), "left untouched") {
		t.Errorf("took over the policy of someone else: %v", err)
	}
	time.Sleep(100 * time.Millisecond) // the watch starts in the background
	if err := c.dyn.Resource(policies[route.SecurityKind]).Namespace("shop").Delete(ctx, "mine", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Changes():
	case <-time.After(5 * time.Second):
		t.Error("a policy deleted by hand goes unnoticed")
	}
}

func TestNoPermissionOnPolicies(t *testing.T) {
	c := cluster(t)
	c.dyn.(*dynfake.FakeDynamicClient).PrependReactor("list", "securitypolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(policies[route.SecurityKind].GroupResource(), "", nil)
	})
	if _, err := c.Policies(context.Background(), "shop"); !errors.Is(err, engine.ErrNoPolicies) {
		t.Errorf("%v", err)
	}
}

func TestJudged(t *testing.T) {
	says := func(status string, generation int64) any {
		return map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": status, "reason": "Invalid", "message": "no secret", "observedGeneration": generation}}}
	}
	for _, tt := range []struct {
		name      string
		ancestors []any
		accepted  bool
		refused   string
	}{
		{"nobody yet", nil, false, ""},
		{"yes", []any{says("True", 2)}, true, ""},
		{"yes, to the previous content", []any{says("True", 1)}, false, ""},
		{"no, to the previous content", []any{says("False", 1)}, false, ""},
		{"no", []any{says("False", 2)}, false, "Invalid: no secret"},
		{"one of two", []any{says("True", 2), says("False", 2)}, false, "Invalid: no secret"},
		{"one of two is late", []any{says("True", 2), says("True", 1)}, false, ""},
	} {
		u := securityPolicy("shop", "x", nil, nil)
		if tt.ancestors != nil {
			u.Object["status"] = map[string]any{"ancestors": tt.ancestors}
		}
		if a, r := judged(u); a != tt.accepted || r != tt.refused {
			t.Errorf("%s: %v %q", tt.name, a, r)
		}
	}
}
