package kube

import (
	"context"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

func httpRoute(ns, name string, labels map[string]string) *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{
		TypeMeta:   metav1.TypeMeta{APIVersion: "gateway.networking.k8s.io/v1", Kind: "HTTPRoute"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
	}
}

func cluster(t *testing.T, objs ...runtime.Object) *Cluster {
	t.Helper()
	s := runtime.NewScheme()
	if err := gwv1.Install(s); err != nil {
		t.Fatal(err)
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(s, map[schema.GroupVersionResource]string{routes: "HTTPRouteList", filters: "HTTPRouteFilterList",
		policies[route.SecurityKind]: "SecurityPolicyList", policies[route.TrafficKind]: "BackendTrafficPolicyList"}, objs...)
	return &Cluster{dyn: dyn, core: fake.NewClientset(), namespace: "ctl", instance: "one", versions: map[string]string{}, watch: newWatches()}
}

func names(rs []gwv1.HTTPRoute) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return strings.Join(out, ",")
}

func TestOnlyOwnRoutes(t *testing.T) {
	ctx := context.Background()
	c := cluster(t,
		httpRoute("shop", "mine", route.Labels("one", "a")),
		httpRoute("shop", "other-instance", route.Labels("two", "a")),
		httpRoute("shop", "by-hand", nil),
		httpRoute("else", "mine-too", route.Labels("one", "b")))

	if rs, err := c.Routes(ctx, "shop"); err != nil || names(rs) != "mine" {
		t.Errorf("own: %s %v", names(rs), err)
	}
	if rs, err := c.ForeignRoutes(ctx); err != nil || names(rs) != "by-hand" {
		t.Errorf("foreign: %s %v", names(rs), err)
	}
	for _, n := range []string{"by-hand", "other-instance"} {
		if err := c.Apply(ctx, *httpRoute("shop", n, route.Labels("one", "a"))); err == nil || !strings.Contains(err.Error(), "left untouched") {
			t.Errorf("%s: %v", n, err)
		}
	}
	if err := c.Delete(ctx, *httpRoute("shop", "gone", nil)); err != nil {
		t.Errorf("deleting what is already gone: %v", err)
	}
}

func TestFilterOfSomeoneElseIsLeftAlone(t *testing.T) {
	c := cluster(t)
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.envoyproxy.io/v1alpha1", "kind": "HTTPRouteFilter",
		"metadata": map[string]any{"name": "autoroute-a-deny", "namespace": "shop"},
	}}
	ctx := context.Background()
	if _, err := c.dyn.Resource(filters).Namespace("shop").Create(ctx, u, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.apply(ctx, filters, u); err == nil || !strings.Contains(err.Error(), "left untouched") {
		t.Fatal(err)
	}
}

func TestState(t *testing.T) {
	ctx := context.Background()
	c := cluster(t)
	// Not a state of ours: ignored.
	if _, err := c.core.CoreV1().ConfigMaps("ctl").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	want := state.Service{Name: "a", Namespace: "shop", Former: []string{"old"}}
	for range 2 { // create, then update
		if err := c.SaveState(ctx, want); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.States(ctx)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got["a"], want) {
		t.Fatalf("%+v %v", got, err)
	}
	for range 2 {
		if err := c.DeleteState(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := c.States(ctx); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}
