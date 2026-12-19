package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/rollout"
	"github.com/twoojoo/openapi-autoroute/internal/route"
)

const (
	hashLabel  = appsv1.DefaultDeploymentUniqueLabelKey
	revision   = "deployment.kubernetes.io/revision"
	sourceNote = "autoroute.twoojoo.github.io/source"
	// GateType is the pod condition of the readiness gate.
	GateType = "autoroute.twoojoo.github.io/routes-ready"

	syncTimeout = 10 * time.Second
)

var services = corev1.SchemeGroupVersion.WithResource("services")

// watched is a local copy of what matters in one namespace.
type watched struct {
	factory   informers.SharedInformerFactory
	stop      chan struct{}
	selectors map[string]labels.Selector // the services being looked at
}

type watches struct {
	mu      sync.Mutex
	byNS    map[string]*watched
	changes chan struct{}
	// policies lists the namespaces where policies are watched, as long as
	// the process lives.
	policies map[string]bool
	forever  chan struct{}
}

// Changes receives a value soon after pods or services change. Several
// changes may give one value.
func (c *Cluster) Changes() <-chan struct{} { return c.watch.changes }

func newWatches() *watches {
	return &watches{byNS: map[string]*watched{}, changes: make(chan struct{}, 1), policies: map[string]bool{}, forever: make(chan struct{})}
}

func (w *watches) changed() {
	select {
	case w.changes <- struct{}{}:
	default:
	}
}

// forget stops a watch that lost its permissions: old copies must not be
// taken for the present.
func (w *watches) forget(ns string, what *watched) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.byNS[ns] == what {
		close(what.stop)
		delete(w.byNS, ns)
	}
}

// inNamespace starts watching on first use. It asks for one object of each kind
// first, because a watch without permissions only fails in the background.
func (c *Cluster) inNamespace(ctx context.Context, ns string) (*watched, error) {
	w := c.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if n := w.byNS[ns]; n != nil {
		return n, nil
	}
	one := metav1.ListOptions{Limit: 1}
	_, err1 := c.core.CoreV1().Pods(ns).List(ctx, one)
	_, err2 := c.core.CoreV1().Services(ns).List(ctx, one)
	_, err3 := c.core.AppsV1().ReplicaSets(ns).List(ctx, one)
	_, err4 := c.core.DiscoveryV1().EndpointSlices(ns).List(ctx, one)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}

	watcher := c.watcher
	if watcher == nil {
		watcher = c.core
	}
	n := &watched{stop: make(chan struct{}), selectors: map[string]labels.Selector{}}
	n.factory = informers.NewSharedInformerFactoryWithOptions(watcher, 0, informers.WithNamespace(ns), informers.WithTransform(slim))
	// Only what changes a decision counts: kubelets touch pods all the time.
	relevant := func(obj any) bool {
		if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			obj = d.Obj
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		switch o := obj.(type) {
		case *corev1.Pod:
			for _, s := range n.selectors {
				if s.Matches(labels.Set(o.Labels)) {
					return true
				}
			}
			return false
		case *corev1.Service:
			_, ok := n.selectors[o.Name]
			return ok
		case *discoveryv1.EndpointSlice:
			return o.Labels[discoveryv1.LabelManagedBy] != "" && c.ours(ns, n, o.Labels[discoveryv1.LabelServiceName])
		}
		return false
	}
	handler := cache.ResourceEventHandlerFuncs{
		AddFunc: func(o any) {
			if relevant(o) {
				w.changed()
			}
		},
		DeleteFunc: func(o any) {
			if relevant(o) {
				w.changed()
			}
		},
		UpdateFunc: func(a, b any) {
			if signature(a) != signature(b) && relevant(b) {
				w.changed()
			}
		},
	}
	var synced []cache.InformerSynced
	for _, i := range []cache.SharedIndexInformer{
		n.factory.Core().V1().Pods().Informer(),
		n.factory.Core().V1().Services().Informer(),
		n.factory.Apps().V1().ReplicaSets().Informer(),
		n.factory.Discovery().V1().EndpointSlices().Informer(),
	} {
		if err := i.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
			if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
				go w.forget(ns, n)
			}
		}); err != nil {
			return nil, err
		}
		if _, err := i.AddEventHandler(handler); err != nil {
			return nil, err
		}
		synced = append(synced, i.HasSynced)
	}
	n.factory.Start(n.stop)
	wait, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	w.mu.Unlock() // the handlers need it
	ok := cache.WaitForCacheSync(wait.Done(), synced...)
	w.mu.Lock()
	if !ok {
		close(n.stop)
		return nil, fmt.Errorf("namespace %s could not be watched in %s", ns, syncTimeout)
	}
	if other := w.byNS[ns]; other != nil { // another service was faster
		close(n.stop)
		return other, nil
	}
	w.byNS[ns] = n
	return n, nil
}

func (c *Cluster) ours(ns string, n *watched, service string) bool {
	s, err := n.factory.Core().V1().Services().Lister().Services(ns).Get(service)
	return err == nil && c.owned().AsSelector().Matches(labels.Set(s.Labels))
}

// slim drops what is never read, to keep the copies small.
func slim(obj any) (any, error) {
	if m, err := meta.Accessor(obj); err == nil {
		m.SetManagedFields(nil)
	}
	switch o := obj.(type) {
	case *appsv1.ReplicaSet:
		o.Spec.Template = corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: o.Spec.Template.Labels}}
	case *corev1.Pod:
		o.Annotations = nil
		o.Spec.Volumes, o.Spec.InitContainers = nil, nil
		for i, c := range o.Spec.Containers {
			o.Spec.Containers[i] = corev1.Container{Name: c.Name, Ports: c.Ports}
		}
	}
	return obj, nil
}

func signature(obj any) string {
	switch o := obj.(type) {
	case *corev1.Pod:
		return fmt.Sprint(o.Status.PodIP, o.Status.Phase, o.DeletionTimestamp != nil, ready(o), o.Labels, started(o))
	case *corev1.Service:
		return fmt.Sprint(o.Spec.Selector, o.Spec.Ports)
	case *discoveryv1.EndpointSlice:
		return fmt.Sprint(serving(o))
	}
	return ""
}

func condition(p *corev1.Pod, t corev1.PodConditionType) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == t && c.Status == corev1.ConditionTrue
	})
}

func ready(p *corev1.Pod) bool { return condition(p, corev1.PodReady) }

// started changes when a container starts or gets ready.
func started(p *corev1.Pod) string {
	out := ""
	for _, s := range p.Status.ContainerStatuses {
		out += fmt.Sprint(s.State.Running != nil, s.Ready)
	}
	return out
}

// Pods groups the pods of a service by version.
func (c *Cluster) Pods(ctx context.Context, svc config.Service) (*engine.Pods, error) {
	n, err := c.inNamespace(ctx, svc.Namespace)
	if err != nil {
		return nil, err
	}
	s, err := n.factory.Core().V1().Services().Lister().Services(svc.Namespace).Get(svc.Service)
	if err != nil {
		return nil, err
	}
	if len(s.Spec.Selector) == 0 {
		return nil, fmt.Errorf("service %s has no selector", s.Name)
	}
	if _, taken := s.Spec.Selector[hashLabel]; taken {
		return nil, fmt.Errorf("service %s already selects one version", s.Name)
	}
	var port *corev1.ServicePort
	for i, p := range s.Spec.Ports {
		if p.Port == int32(svc.Port) && p.Protocol != corev1.ProtocolUDP {
			port = &s.Spec.Ports[i]
		}
	}
	if port == nil {
		return nil, fmt.Errorf("service %s has no port %d", s.Name, svc.Port)
	}
	sel := labels.SelectorFromSet(s.Spec.Selector)
	c.watch.mu.Lock()
	n.selectors[s.Name] = sel
	c.watch.mu.Unlock()

	pods, err := n.factory.Core().V1().Pods().Lister().Pods(svc.Namespace).List(sel)
	if err != nil {
		return nil, err
	}
	// Ready pods first, then the newest: the document comes from the first.
	sort.Slice(pods, func(i, j int) bool {
		a, b := pods[i], pods[j]
		if ready(a) != ready(b) {
			return ready(a)
		}
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return b.CreationTimestamp.Before(&a.CreationTimestamp)
		}
		return a.Name < b.Name
	})
	byID := map[string]*engine.PodVersion{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		id := p.Labels[hashLabel]
		if id == "" {
			return nil, fmt.Errorf("pod %s has no %s label: it does not belong to a Deployment", p.Name, hashLabel)
		}
		v := byID[id]
		if v == nil {
			v = &engine.PodVersion{ID: id, Phase: rollout.Leaving, LabelKey: hashLabel}
			byID[id] = v
		}
		if p.DeletionTimestamp != nil {
			continue
		}
		if ready(p) || s.Spec.PublishNotReadyAddresses && p.Status.PodIP != "" {
			v.Phase = rollout.Active
		} else if v.Phase == rollout.Leaving {
			v.Phase = rollout.Starting
		}
		if a := address(p, port); a != "" && p.Status.Phase == corev1.PodRunning {
			v.Addresses = append(v.Addresses, a)
		}
		if slices.ContainsFunc(p.Spec.ReadinessGates, func(g corev1.PodReadinessGate) bool { return g.ConditionType == GateType }) && !condition(p, GateType) {
			v.Gated = append(v.Gated, p.Name)
		}
	}
	out := &engine.Pods{}
	for _, v := range byID {
		out.Versions = append(out.Versions, *v)
	}
	sort.Slice(out.Versions, func(i, j int) bool { return out.Versions[i].ID < out.Versions[j].ID })
	out.Target, err = target(n, svc.Namespace, sel)
	return out, err
}

func address(p *corev1.Pod, port *corev1.ServicePort) string {
	if p.Status.PodIP == "" {
		return ""
	}
	number := port.TargetPort.IntVal
	if port.TargetPort.Type == intstr.String {
		for _, c := range p.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == port.TargetPort.StrVal {
					number = cp.ContainerPort
				}
			}
		}
	} else if number == 0 {
		number = port.Port
	}
	if number == 0 {
		return ""
	}
	return net.JoinHostPort(p.Status.PodIP, strconv.Itoa(int(number)))
}

// target is the version with the highest revision: a rollback raises it too.
// With several Deployments behind one service there is no such thing.
func target(n *watched, ns string, sel labels.Selector) (string, error) {
	all, err := n.factory.Apps().V1().ReplicaSets().Lister().ReplicaSets(ns).List(labels.Everything())
	if err != nil {
		return "", err
	}
	best, id := -1, ""
	var owner types.UID
	for _, rs := range all {
		if !sel.Matches(labels.Set(rs.Spec.Template.Labels)) {
			continue
		}
		o := metav1.GetControllerOf(rs)
		if o == nil {
			continue
		}
		rev, err := strconv.Atoi(rs.Annotations[revision])
		if err != nil {
			continue
		}
		// A Deployment scaled to zero still has its ReplicaSets.
		if owner != "" && owner != o.UID {
			return "", nil
		}
		owner = o.UID
		if rev > best {
			best, id = rev, rs.Labels[hashLabel]
		}
	}
	return id, nil
}

// serving tells whether a gateway finds at least one address.
func serving(s *discoveryv1.EndpointSlice) bool {
	return slices.ContainsFunc(s.Endpoints, func(e discoveryv1.Endpoint) bool {
		return len(e.Addresses) > 0 && (e.Conditions.Ready == nil || *e.Conditions.Ready)
	})
}

// EnsureService copies the original Service, narrowed to one version.
func (c *Cluster) EnsureService(ctx context.Context, svc config.Service, v engine.PodVersion) (bool, error) {
	if v.ID == "" || v.LabelKey == "" {
		return false, errors.New("unknown version")
	}
	n, err := c.inNamespace(ctx, svc.Namespace)
	if err != nil {
		return false, err
	}
	lister := n.factory.Core().V1().Services().Lister().Services(svc.Namespace)
	from, err := lister.Get(svc.Service)
	if err != nil {
		return false, err
	}
	name := route.ServiceName(svc.Name, v.ID)
	spec := corev1.ServiceSpec{
		Type:                     corev1.ServiceTypeClusterIP,
		Selector:                 map[string]string{v.LabelKey: v.ID},
		SessionAffinity:          from.Spec.SessionAffinity,
		SessionAffinityConfig:    from.Spec.SessionAffinityConfig,
		PublishNotReadyAddresses: from.Spec.PublishNotReadyAddresses,
		InternalTrafficPolicy:    from.Spec.InternalTrafficPolicy,
		TrafficDistribution:      from.Spec.TrafficDistribution,
		IPFamilyPolicy:           from.Spec.IPFamilyPolicy,
	}
	for k, val := range from.Spec.Selector {
		spec.Selector[k] = val
	}
	for _, p := range from.Spec.Ports {
		spec.Ports = append(spec.Ports, corev1.ServicePort{
			Name: p.Name, Protocol: p.Protocol, Port: p.Port, TargetPort: p.TargetPort, AppProtocol: p.AppProtocol,
		})
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(raw)
	note := hex.EncodeToString(sum[:8])
	if cur, err := lister.Get(name); err != nil || cur.Annotations[sourceNote] != note {
		obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
		if err != nil {
			return false, err
		}
		_, err = c.apply(ctx, services, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{
				"name": name, "namespace": svc.Namespace, "labels": toAny(route.Labels(c.instance, svc.Name)),
				"annotations": map[string]any{sourceNote: note},
				"ownerReferences": []any{map[string]any{
					"apiVersion": "v1", "kind": "Service", "name": from.Name, "uid": string(from.UID),
				}},
			},
			"spec": obj,
		}})
		if err != nil {
			return false, err
		}
	}
	found, err := n.factory.Discovery().V1().EndpointSlices().Lister().EndpointSlices(svc.Namespace).
		List(labels.SelectorFromSet(labels.Set{discoveryv1.LabelServiceName: name}))
	return slices.ContainsFunc(found, serving), err
}

// VersionServices lists only what EnsureService created.
func (c *Cluster) VersionServices(ctx context.Context, ns string) ([]engine.VersionService, error) {
	n, err := c.inNamespace(ctx, ns)
	if err != nil {
		return nil, err
	}
	all, err := n.factory.Core().V1().Services().Lister().Services(ns).List(c.owned().AsSelector())
	if err != nil {
		return nil, err
	}
	var out []engine.VersionService
	for _, s := range all {
		if s.Annotations[sourceNote] != "" {
			out = append(out, engine.VersionService{Name: s.Name, Service: s.Labels[route.ServiceLabel]})
		}
	}
	return out, nil
}

func (c *Cluster) DeleteService(ctx context.Context, ns, name string) error {
	cli := c.core.CoreV1().Services(ns)
	s, err := cli.Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		if !c.owned().AsSelector().Matches(labels.Set(s.Labels)) || s.Annotations[sourceNote] == "" {
			return errors.New("not created by this instance: left untouched")
		}
		err = cli.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &s.UID}})
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// OpenGate sets the condition a pod waits for.
func (c *Cluster) OpenGate(ctx context.Context, ns, pod string) error {
	patch, err := json.Marshal(map[string]any{"status": map[string]any{"conditions": []any{map[string]any{
		"type": GateType, "status": "True", "reason": "RoutesReady",
		"lastTransitionTime": metav1.Now().UTC().Format(time.RFC3339),
	}}}})
	if err != nil {
		return err
	}
	_, err = c.core.CoreV1().Pods(ns).Patch(ctx, pod, types.StrategicMergePatchType, patch, metav1.PatchOptions{}, "status")
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Tell records an event on a pod, where people look when it is not ready.
func (c *Cluster) Tell(ctx context.Context, ns, pod, message string) error {
	now := metav1.Now()
	_, err := c.core.CoreV1().Events(ns).Create(ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{GenerateName: "autoroute-", Namespace: ns},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: ns, Name: pod, UID: c.podUID(ns, pod)},
		Reason:         "RoutesNotReady", Message: message[:min(len(message), 1000)], Type: corev1.EventTypeWarning,
		Source:         corev1.EventSource{Component: route.ManagedBy},
		FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}, metav1.CreateOptions{})
	return err
}

func (c *Cluster) podUID(ns, pod string) types.UID {
	c.watch.mu.Lock()
	n := c.watch.byNS[ns]
	c.watch.mu.Unlock()
	if n == nil {
		return ""
	}
	p, err := n.factory.Core().V1().Pods().Lister().Pods(ns).Get(pod)
	if err != nil {
		return ""
	}
	return p.UID
}
