// Package rollout decides which versions of a service each endpoint goes to
// while several run side by side. It has no I/O and no clock: the same
// versions always give the same routes, so a rollback is just another rollout.
package rollout

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/twoojoo/openapi-autoroute/internal/expose"
)

type Phase int

const (
	// Starting versions have pods, none of which takes traffic yet. What they
	// take away applies already, what they add does not.
	Starting Phase = iota
	Active
	// Leaving versions only have pods shutting down. The service may still
	// send them a last request, so they count until they are gone.
	Leaving
)

// Version is a set of identical pods whose document is known.
type Version struct {
	ID    string
	Phase Phase
	Ops   []expose.Operation
}

type Input struct {
	Versions []Version
	// Target is the version the service is moving to.
	Target string
	// Lingering operations are in no version any more, but still routed.
	Lingering []expose.Operation
	// Immediate closes what the target no longer has, instead of sending it to
	// the old pods.
	Immediate bool
	Options   expose.Options
}

// Placed is an endpoint and the versions it goes to.
type Placed struct {
	expose.Endpoint
	// Versions is empty when every pod can answer.
	Versions []string
	// Anywhere is true when every pod taking traffic now can answer, even if
	// one that is starting cannot.
	Anywhere bool
}

type version struct {
	Version
	byKey map[string]expose.Operation
	// auth is what the version itself asks, by key.
	auth map[string]string
}

func key(o expose.Operation) string { return o.Method + " " + expose.Shape(o.Path) }

// unify gives each endpoint one policy for all versions, as a gateway can only
// have one. What asks more of callers applies with the first ready pod. What
// asks less, or something else, waits until the old pods are gone: they may
// count on the gateway. It returns false when there are no policies.
func unify(present []version, target string, tighter func(a, b string) bool) bool {
	any := false
	for _, v := range present {
		for _, o := range v.Ops {
			any = any || o.Policy != expose.Policy{}
		}
	}
	if !any {
		return false
	}
	agreed := map[string]expose.Policy{}
	newest := map[string]expose.Policy{}
	ordered := slices.Clone(present)
	slices.SortStableFunc(ordered, func(a, b version) int { // the target comes last
		if (a.ID == target) != (b.ID == target) {
			if a.ID == target {
				return 1
			}
			return -1
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, v := range ordered {
		if v.Phase == Starting {
			continue
		}
		for k, o := range v.byKey {
			if !o.Public {
				continue
			}
			if p, ok := agreed[k]; !ok || tighter(o.Policy.Auth, p.Auth) {
				agreed[k] = o.Policy
			}
			newest[k] = o.Policy
		}
	}
	for i := range present {
		v := &present[i]
		v.auth = map[string]string{}
		apply := func(o *expose.Operation) {
			if p, ok := agreed[key(*o)]; ok && o.Public {
				o.Policy = expose.Policy{Auth: p.Auth, CORS: p.CORS, Limit: newest[key(*o)].Limit, Counter: newest[key(*o)].Counter}
			}
		}
		for k, o := range v.byKey {
			v.auth[k] = o.Policy.Auth
			apply(&o)
			v.byKey[k] = o
		}
		v.Ops = slices.Clone(v.Ops)
		for j := range v.Ops {
			apply(&v.Ops[j])
		}
	}
	return true
}

// Compute places every public endpoint.
func Compute(in Input) ([]Placed, []expose.Skipped) {
	present := make([]version, 0, len(in.Versions))
	private := map[string]expose.Operation{}
	hide := func(o expose.Operation) {
		o.Public = false
		private[o.Method+" "+o.Path] = o
	}
	for _, v := range in.Versions {
		for _, o := range v.Ops {
			if !o.Public {
				hide(o)
			}
		}
		v.Ops = append(slices.Clone(v.Ops), in.Lingering...)
		p := version{Version: v, byKey: map[string]expose.Operation{}}
		for _, o := range v.Ops {
			if old, ok := p.byKey[key(o)]; !ok || old.Public {
				p.byKey[key(o)] = o
			}
		}
		present = append(present, p)
	}
	for _, o := range in.Lingering {
		if !o.Public {
			hide(o)
		}
	}

	closed := func(string) bool { return false }
	for _, v := range present {
		if v.ID == in.Target && v.Phase == Active {
			closed = func(k string) bool {
				o, has := v.byKey[k]
				return has && !o.Public || !has && in.Immediate
			}
		}
	}
	for _, v := range present {
		for k, o := range v.byKey {
			if o.Public && closed(k) {
				hide(o)
			}
		}
	}
	others := make([]expose.Operation, 0, len(private))
	for _, k := range slices.Sorted(maps.Keys(private)) {
		others = append(others, private[k])
	}

	policies := unify(present, in.Target, in.Options.Tighter)

	type dest struct {
		Placed
		to map[string]bool
		// all is true when the service itself can be the destination.
		all bool
	}
	found := map[string]*dest{}
	skipped := map[expose.Skipped]bool{}
	for _, v := range present {
		if v.Phase != Active {
			continue
		}
		ops := slices.Clone(v.Ops)
		for i, o := range ops {
			ops[i].Public = v.byKey[key(o)].Public && !closed(key(o))
		}
		own := in.Options
		shared := own
		if len(present) > 1 {
			shared.Private = others
			for _, w := range present {
				if !policies {
					break
				}
				for _, o := range w.Ops {
					o.Public = w.byKey[key(o)].Public && !closed(key(o))
					if o.Public {
						shared.Public = append(shared.Public, o)
					}
				}
			}
		}
		// With the private paths of every version carved out, the expression is
		// the same in all of them and traffic keeps spreading over all pods.
		resolved, skip := expose.Resolve(ops, shared)
		place := func(rs []expose.Resolved, alone bool) {
			for _, e := range expose.Endpoints(rs, ops, own) {
				to, all, anywhere := map[string]bool{v.ID: true}, true, true
				for _, w := range present {
					o, has := w.byKey[key(e.Operation)]
					// A version about to start must not get requests its
					// own rules would have stopped.
					early := w.auth[key(e.Operation)] != o.Policy.Auth && in.Options.Tighter(w.auth[key(e.Operation)], o.Policy.Auth)
					ok := has && o.Public && !early && expose.Accepts(o, e.Operation, own.ParamPatterns) && (!alone || w.ID == v.ID)
					all = all && ok
					if w.Phase == Active {
						anywhere = anywhere && ok
						if ok {
							to[w.ID] = true
						}
					}
				}
				id := e.Method + " " + e.Type + " " + e.Value
				d := found[id]
				if d == nil {
					d = &dest{Placed: Placed{Endpoint: e.Endpoint}, to: map[string]bool{}}
					found[id] = d
				}
				// Versions may name the parameter differently.
				if v.ID == in.Target || e.Template < d.Template && !d.to[in.Target] {
					d.Template = e.Template
				}
				maps.Copy(d.to, to)
				d.all = d.all || all
				d.Anywhere = d.Anywhere || anywhere
			}
		}
		place(resolved, false)
		if len(skip) > 0 && len(shared.Private) > 0 {
			// What another version hides may make this one impossible to
			// publish everywhere: then it goes to its own pods only.
			again := map[string]bool{}
			for _, s := range skip {
				again[s.Method+" "+s.Template] = true
			}
			rs, skipOwn := expose.Resolve(ops, own)
			rs = slices.DeleteFunc(rs, func(r expose.Resolved) bool { return !again[r.Method+" "+r.Path] })
			place(rs, true)
			skip = skipOwn
		}
		for _, s := range skip {
			skipped[s] = true
		}
	}

	out := make([]Placed, 0, len(found))
	for _, d := range found {
		if !d.all {
			d.Versions = slices.Sorted(maps.Keys(d.to))
		}
		out = append(out, d.Placed)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return strings.Join([]string{a.Template, a.Method, a.Value}, "\x00") < strings.Join([]string{b.Template, b.Method, b.Value}, "\x00")
	})
	sk := slices.Collect(maps.Keys(skipped))
	sort.Slice(sk, func(i, j int) bool {
		return sk[i].Template+" "+sk[i].Method+sk[i].Reason < sk[j].Template+" "+sk[j].Method+sk[j].Reason
	})
	return out, sk
}
