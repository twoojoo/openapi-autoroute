package engine

import (
	"context"

	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

// ReadOnly wraps a cluster so that nothing is ever written to it: changes stay
// in memory. Without a cluster it starts from nothing. It backs the plan
// command and the observe mode.
type ReadOnly struct {
	Cluster Cluster // may be nil
	states  map[string]state.Service
}

func (m *ReadOnly) Policies(ctx context.Context, ns string) ([]route.Object, error) {
	if m.Cluster == nil {
		return nil, nil
	}
	return m.Cluster.Policies(ctx, ns)
}

func (m *ReadOnly) GatewayPolicies(ctx context.Context) ([]GatewayPolicy, error) {
	if m.Cluster == nil {
		return nil, nil
	}
	return m.Cluster.GatewayPolicies(ctx)
}

// ApplyPolicy says yes, to show where things would end up.
func (m *ReadOnly) ApplyPolicy(context.Context, route.Object) (bool, error) { return true, nil }
func (m *ReadOnly) DeletePolicy(context.Context, route.Object) error        { return nil }

func (m *ReadOnly) Routes(ctx context.Context, ns string) ([]gwv1.HTTPRoute, error) {
	if m.Cluster == nil {
		return nil, nil
	}
	return m.Cluster.Routes(ctx, ns)
}

func (m *ReadOnly) ForeignRoutes(ctx context.Context) ([]gwv1.HTTPRoute, error) {
	if m.Cluster == nil {
		return nil, nil
	}
	return m.Cluster.ForeignRoutes(ctx)
}

func (m *ReadOnly) States(ctx context.Context) (map[string]state.Service, error) {
	if m.states == nil {
		m.states = map[string]state.Service{}
		if m.Cluster != nil {
			s, err := m.Cluster.States(ctx)
			if err != nil {
				m.states = nil
				return nil, err
			}
			m.states = s
		}
	}
	out := map[string]state.Service{}
	for k, v := range m.states {
		out[k] = v
	}
	return out, nil
}

func (m *ReadOnly) SaveState(_ context.Context, s state.Service) error {
	m.states[s.Name] = s
	return nil
}

func (m *ReadOnly) DeleteState(_ context.Context, name string) error {
	delete(m.states, name)
	return nil
}

func (m *ReadOnly) Apply(context.Context, gwv1.HTTPRoute) error  { return nil }
func (m *ReadOnly) Delete(context.Context, gwv1.HTTPRoute) error { return nil }

func (m *ReadOnly) Pods(ctx context.Context, svc config.Service) (*Pods, error) {
	if m.Cluster == nil {
		return nil, ErrNoCluster
	}
	return m.Cluster.Pods(ctx, svc)
}

func (m *ReadOnly) EnsureService(context.Context, config.Service, PodVersion) (bool, error) {
	return true, nil
}
func (m *ReadOnly) VersionServices(context.Context, string) ([]VersionService, error) {
	return nil, nil
}
func (m *ReadOnly) DeleteService(context.Context, string, string) error { return nil }
func (m *ReadOnly) OpenGate(context.Context, string, string) error      { return nil }
func (m *ReadOnly) Tell(context.Context, string, string, string) error  { return nil }
