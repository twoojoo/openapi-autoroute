// Package kube implements engine.Cluster on a real cluster.
package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

const stateKey = "state.json"

// maxState leaves some room in the 1 MiB a ConfigMap can hold.
const maxState = 900 << 10

var (
	routes  = gwv1.SchemeGroupVersion.WithResource("httproutes")
	filters = schema.GroupVersionResource{Group: route.FilterGroup, Version: "v1alpha1", Resource: "httproutefilters"}
)

type Cluster struct {
	dyn     dynamic.Interface
	core    kubernetes.Interface
	watcher kubernetes.Interface // like core, for long requests; core when nil
	// dynWatcher is the same for dyn.
	dynWatcher dynamic.Interface
	namespace  string // where the state lives
	instance   string
	versions   map[string]string // resourceVersion of each state, for safe updates
	watch      *watches
}

// Config uses the given kubeconfig, or the pod's service account when it
// runs in a cluster and no file is given. It also returns the namespace.
func Config(kubeconfig, kubecontext string) (*rest.Config, string, error) {
	if kubeconfig == "" && kubecontext == "" && os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		cfg, err := rest.InClusterConfig()
		if err != nil {
			return nil, "", err
		}
		ns, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		return cfg, strings.TrimSpace(string(ns)), err
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubecontext})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, "", err
	}
	ns, _, err := cc.Namespace()
	return cfg, ns, err
}

func New(cfg *rest.Config, namespace, instance string) (*Cluster, error) {
	cfg = rest.CopyConfig(cfg)
	cfg.UserAgent = route.ManagedBy
	cfg.Timeout = 30 * time.Second
	cfg.QPS, cfg.Burst = 50, 100 // the default would slow down a rollout
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 0 // it would cut the watches too
	watcher, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dynWatcher, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Cluster{dyn: dyn, core: core, watcher: watcher, dynWatcher: dynWatcher, namespace: namespace, instance: instance, versions: map[string]string{}, watch: newWatches()}, nil
}

func (c *Cluster) owned() labels.Set {
	return labels.Set{route.ManagedByLabel: route.ManagedBy, route.InstanceLabel: c.instance}
}

func (c *Cluster) Routes(ctx context.Context, ns string) ([]gwv1.HTTPRoute, error) {
	return c.list(ctx, ns, c.owned().String())
}

func (c *Cluster) ForeignRoutes(ctx context.Context) ([]gwv1.HTTPRoute, error) {
	return c.list(ctx, metav1.NamespaceAll, route.ManagedByLabel+"!="+route.ManagedBy)
}

func (c *Cluster) list(ctx context.Context, ns, selector string) ([]gwv1.HTTPRoute, error) {
	l, err := c.dyn.Resource(routes).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	out := make([]gwv1.HTTPRoute, len(l.Items))
	for i, u := range l.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Cluster) Apply(ctx context.Context, r gwv1.HTTPRoute) error {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&r)
	if err != nil {
		return err
	}
	delete(obj, "status")
	u := &unstructured.Unstructured{Object: obj}
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	written, err := c.apply(ctx, routes, u)
	if err != nil || !route.IsDeny(r) {
		return err
	}
	// Owned by the route, so that Kubernetes deletes the two together. Until
	// it exists the rule answers with an error: still closed.
	_, err = c.apply(ctx, filters, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": filters.GroupVersion().String(), "kind": route.FilterKind,
		"metadata": map[string]any{
			"name": r.Name, "namespace": r.Namespace, "labels": toAny(r.Labels),
			"ownerReferences": []any{map[string]any{
				"apiVersion": r.APIVersion, "kind": r.Kind, "name": r.Name, "uid": string(written.GetUID()),
			}},
		},
		"spec": map[string]any{"directResponse": map[string]any{"statusCode": int64(404)}},
	}})
	if err != nil {
		return fmt.Errorf("denyPrefixes needs the HTTPRouteFilter of Envoy Gateway: %w", err)
	}
	return nil
}

func (c *Cluster) apply(ctx context.Context, gvr schema.GroupVersionResource, u *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	cli := c.dyn.Resource(gvr).Namespace(u.GetNamespace())
	cur, err := cli.Get(ctx, u.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, err
	case !c.owned().AsSelector().Matches(labels.Set(cur.GetLabels())):
		return nil, fmt.Errorf("a %s with this name exists and is not managed by this instance: left untouched", u.GetKind())
	}
	return cli.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: route.ManagedBy, Force: true})
}

func toAny(in map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (c *Cluster) Delete(ctx context.Context, r gwv1.HTTPRoute) error {
	// The UID makes sure this is the route that was listed, not a new one.
	err := c.dyn.Resource(routes).Namespace(r.Namespace).Delete(ctx, r.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &r.UID},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Cluster) stateName(service string) string {
	return "autoroute-state-" + c.instance + "-" + service
}

func (c *Cluster) States(ctx context.Context) (map[string]state.Service, error) {
	l, err := c.core.CoreV1().ConfigMaps(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: c.owned().String()})
	if err != nil {
		return nil, err
	}
	out := map[string]state.Service{}
	clear(c.versions)
	for _, cm := range l.Items {
		raw, ok := cm.Data[stateKey]
		if !ok {
			continue
		}
		var s state.Service
		err := json.Unmarshal([]byte(raw), &s)
		if err == nil && s.Name == "" {
			err = errors.New("no service name")
		}
		if err != nil {
			return nil, fmt.Errorf("configmap %s is damaged, delete it to rebuild the state from the routes: %w", cm.Name, err)
		}
		out[s.Name] = s
		c.versions[s.Name] = cm.ResourceVersion
	}
	return out, nil
}

// SaveState fails if the state changed since States, for example because of
// the prune command: the next cycle then starts from the new one.
func (c *Cluster) SaveState(ctx context.Context, s state.Service) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(raw) > maxState && s.Versions != nil {
		// Only useful if a version stops answering after a restart.
		s.Versions = nil
		if raw, err = json.Marshal(s); err != nil {
			return err
		}
	}
	l := maps.Clone(c.owned())
	l[route.ServiceLabel] = s.Name
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: c.stateName(s.Name), Namespace: c.namespace, Labels: l, ResourceVersion: c.versions[s.Name]},
		Data:       map[string]string{stateKey: string(raw)},
	}
	cli := c.core.CoreV1().ConfigMaps(c.namespace)
	if _, known := c.versions[s.Name]; !known {
		cm, err = cli.Create(ctx, cm, metav1.CreateOptions{})
	} else {
		cm, err = cli.Update(ctx, cm, metav1.UpdateOptions{})
	}
	if err == nil {
		c.versions[s.Name] = cm.ResourceVersion
	}
	return err
}

func (c *Cluster) DeleteState(ctx context.Context, name string) error {
	err := c.core.CoreV1().ConfigMaps(c.namespace).Delete(ctx, c.stateName(name), metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Lead runs fn while this process is the leader. It returns when the context
// ends or the lease is lost; the process should then exit.
func (c *Cluster) Lead(ctx context.Context, id string, fn func(context.Context)) {
	leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Name: "autoroute-" + c.instance, Namespace: c.namespace},
			Client:     c.core.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: id},
		},
		ReleaseOnCancel: true,
		LeaseDuration:   15 * time.Second,
		RenewDeadline:   10 * time.Second,
		RetryPeriod:     2 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: fn,
			OnStoppedLeading: func() {},
		},
	})
}
