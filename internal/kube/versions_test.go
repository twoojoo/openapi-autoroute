package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

var app = map[string]string{"app": "orders"}

func with(version string) map[string]string {
	return map[string]string{"app": "orders", hashLabel: version}
}

func newPod(name, version, ip string, ready bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name, Labels: with(version)},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 3000}}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip},
	}
	if ready {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func replicaSet(version, owner string, rev int) *appsv1.ReplicaSet {
	yes := true
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: owner + version, Labels: with(version),
			Annotations:     map[string]string{revision: fmt.Sprint(rev)},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: owner, UID: types.UID(owner), Controller: &yes}}},
		Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: with(version)}}},
	}
}

func original() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "orders", UID: "u1", Labels: map[string]string{"monitor": "yes"}},
		Spec: corev1.ServiceSpec{Selector: app, ClusterIP: "10.0.0.1", SessionAffinity: corev1.ServiceAffinityClientIP,
			Ports: []corev1.ServicePort{{Name: "web", Port: 80, TargetPort: intstr.FromString("http"), NodePort: 30000}}},
	}
}

var orders = config.Service{Name: "orders", Namespace: "shop", Service: "orders", Port: 80}

func describe(p *engine.Pods) string {
	out := "target " + p.Target
	for _, v := range p.Versions {
		out += fmt.Sprintf(" | %s %d %s", v.ID, v.Phase, strings.Join(v.Addresses, ","))
		if len(v.Gated) > 0 {
			out += " gated " + strings.Join(v.Gated, ",")
		}
	}
	return out
}

func TestPods(t *testing.T) {
	leaving := newPod("gone", "v0", "10.1.0.9", true)
	leaving.DeletionTimestamp, leaving.Finalizers = &metav1.Time{Time: time.Now()}, []string{"x"}
	gated := newPod("b1", "v2", "10.1.0.2", false)
	gated.Spec.ReadinessGates = []corev1.PodReadinessGate{{ConditionType: GateType}}
	done := newPod("evicted", "v7", "10.1.0.8", false)
	done.Status.Phase = corev1.PodFailed
	stranger := newPod("stranger", "v9", "10.1.0.7", true)
	stranger.Labels["app"] = "other"

	c := cluster(t)
	c.core = fake.NewClientset(original(), leaving, gated, done, stranger,
		newPod("a1", "v1", "10.1.0.1", true), newPod("a2", "v1", "10.1.0.3", false),
		replicaSet("v1", "d", 1), replicaSet("v2", "d", 12), replicaSet("v0", "d", 9))
	got, err := c.Pods(t.Context(), orders)
	if want := "target v2 | v0 2  | v1 1 10.1.0.1:3000,10.1.0.3:3000 | v2 0 10.1.0.2:3000 gated b1"; err != nil || describe(got) != want {
		t.Fatalf("\n got %s %v\nwant %s", describe(got), err, want)
	}

	if err := c.OpenGate(t.Context(), "shop", "b1"); err != nil {
		t.Fatal(err)
	}
	p, _ := c.core.CoreV1().Pods("shop").Get(t.Context(), "b1", metav1.GetOptions{})
	if !condition(p, GateType) {
		t.Fatal("gate still closed")
	}
	select {
	case <-c.Changes(): // from the first listing
	default:
	}
	p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue})
	if _, err := c.core.CoreV1().Pods("shop").UpdateStatus(t.Context(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Changes():
	case <-time.After(5 * time.Second):
		t.Fatal("no change noticed")
	}

	c.core = fake.NewClientset(original(), newPod("a1", "v1", "1", true), replicaSet("v1", "blue", 1), replicaSet("v2", "green", 5))
	c.watch = newWatches()
	if got, err := c.Pods(t.Context(), orders); err != nil || got.Target != "" {
		t.Fatalf("two deployments: %v %v", got, err)
	}
}

func TestVersionsNotVisible(t *testing.T) {
	bare := newPod("a", "", "1", true)
	delete(bare.Labels, hashLabel)
	outside, hashed := original(), original()
	outside.Spec.Selector = nil
	hashed.Spec.Selector = with("v1")
	for want, objs := range map[string][]runtime.Object{
		"does not belong to a Deployment": {original(), bare},
		"has no selector":                 {outside},
		"already selects one version":     {hashed},
		"not found":                       {},
	} {
		c := cluster(t)
		c.core = fake.NewClientset(objs...)
		if _, err := c.Pods(t.Context(), orders); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	c := cluster(t)
	f := fake.NewClientset(original())
	f.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", nil)
	})
	c.core = f
	if _, err := c.Pods(t.Context(), orders); !apierrors.IsForbidden(err) && (err == nil || !strings.Contains(err.Error(), "forbidden")) {
		t.Errorf("without permission: %v", err)
	}
}

func TestVersionServices(t *testing.T) {
	ctx := context.Background()
	name := route.ServiceName("orders", "v1")
	slice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "s", Labels: map[string]string{discoveryv1.LabelServiceName: name}},
		Endpoints:  []discoveryv1.Endpoint{{Addresses: []string{"10.1.0.1"}}},
	}
	foreign := original()
	foreign.Name, foreign.Labels = route.ServiceName("orders", "v2"), nil
	c := cluster(t)
	c.core = fake.NewClientset(original(), foreign, slice)

	var s corev1.Service // the fake client cannot create with an apply
	c.dyn.(*dynfake.FakeDynamicClient).PrependReactor("patch", "services", func(a clienttesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{Object: map[string]any{}}, json.Unmarshal(a.(clienttesting.PatchAction).GetPatch(), &s)
	})
	ok, err := c.EnsureService(ctx, orders, engine.PodVersion{ID: "v1", LabelKey: hashLabel})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	b, _ := json.Marshal(s.Spec)
	if s.Name != name || s.Spec.Selector[hashLabel] != "v1" || s.Spec.Selector["app"] != "orders" || s.Spec.ClusterIP != "" || s.Spec.Ports[0].NodePort != 0 ||
		s.Spec.Ports[0].TargetPort.StrVal != "http" || s.Spec.SessionAffinity != corev1.ServiceAffinityClientIP ||
		s.OwnerReferences[0].UID != "u1" || s.Labels["monitor"] != "" {
		t.Fatalf("%s %+v", b, s.ObjectMeta)
	}
	if len(route.ServiceName(strings.Repeat("a", 50), "v1")) > 63 {
		t.Fatal("name too long")
	}
	if err := c.DeleteService(ctx, "shop", foreign.Name); err == nil {
		t.Fatal("deleted somebody else's service")
	}
	if err := c.DeleteService(ctx, "shop", "orders"); err == nil {
		t.Fatal("deleted the original service")
	}
}

func TestLargeStateFits(t *testing.T) {
	c := cluster(t)
	var ops []state.Op
	for i := range 4000 {
		ops = append(ops, state.Op{Path: fmt.Sprintf("/api/resource-%d/{id}/items/{itemId}/details", i), Method: "GET", Public: true})
	}
	s := state.Service{Name: "big", Ops: ops, Versions: map[string][]state.Op{"v1": ops, "v2": ops, "v3": ops}}
	if err := c.SaveState(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	cm, err := c.core.CoreV1().ConfigMaps("ctl").Get(t.Context(), c.stateName("big"), metav1.GetOptions{})
	if err != nil || len(cm.Data[stateKey]) > maxState {
		t.Fatal(len(cm.Data[stateKey]), err)
	}
	got, err := c.States(t.Context())
	if err != nil || len(got["big"].Ops) != len(ops) {
		t.Fatal(err)
	}
}
