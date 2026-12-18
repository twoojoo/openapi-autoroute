// Package state remembers the operations a service used to have, so that one
// missing from the document is not dropped at once. It has no I/O.
package state

import (
	"sort"
	"time"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// guardFloor is the number of removals always allowed at once: on a small API
// a percentage would block ordinary changes.
const guardFloor = 5

// Op is a known operation. Private ones are kept too: during a rollout old
// pods may still serve a private path that the new document no longer lists.
type Op struct {
	Path         string                `json:"path"`
	Method       string                `json:"method"`
	Params       map[string]spec.Param `json:"params,omitempty"`
	Public       bool                  `json:"public,omitempty"`
	MissingSince *time.Time            `json:"missingSince,omitempty"`
}

type Service struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// Former lists namespaces the service moved from whose routes may still
	// have to be deleted.
	Former []string `json:"former,omitempty"`
	Ops    []Op     `json:"ops"`
	// RemovedSince is set when the service left the configuration.
	RemovedSince *time.Time `json:"removedSince,omitempty"`
	// Pruned confirms the removal of a service that left the configuration.
	Pruned bool `json:"pruned,omitempty"`
}

type Policy struct {
	Removal    config.Removal
	MaxPercent int
}

type Report struct {
	// Pending counts public operations missing from the document but still routed.
	Pending int
	// Held is true when too many would go at once, so none did.
	Held bool
}

// Merge combines what was known with the operations of a fresh document.
func Merge(prev []Op, doc []expose.Operation, now time.Time, p Policy) ([]Op, Report) {
	type key struct{ path, method string }
	next := make([]Op, 0, len(doc))
	current := map[key]bool{}
	for _, o := range doc {
		k := key{o.Path, o.Method}
		if current[k] {
			continue
		}
		current[k] = true
		next = append(next, Op{Path: o.Path, Method: o.Method, Params: clean(o.Params), Public: o.Public})
	}

	var kept, expired []Op
	public, leaving := 0, 0
	for _, o := range prev {
		if o.Public {
			public++
		}
		if current[key{o.Path, o.Method}] {
			continue
		}
		if o.MissingSince == nil {
			t := now.UTC().Truncate(time.Second)
			o.MissingSince = &t
		}
		if due(*o.MissingSince, now, p.Removal) {
			expired = append(expired, o)
			if o.Public {
				leaving++
			}
		} else {
			kept = append(kept, o)
		}
	}
	var r Report
	if leaving > guardFloor && leaving*100 > public*p.MaxPercent {
		r.Held = true
		kept = append(kept, expired...)
	}
	for _, o := range kept {
		if o.Public {
			r.Pending++
		}
	}
	next = append(next, kept...)
	Sort(next)
	return next, r
}

// Due tells whether a service removed from the configuration can go.
func Due(since, now time.Time, r config.Removal) bool { return due(since, now, r) }

func due(since, now time.Time, r config.Removal) bool {
	switch r.Policy {
	case config.RemovalImmediate:
		return true
	case config.RemovalManual:
		return false
	}
	return now.Sub(since) >= r.After.Std()
}

// Prune forgets every operation waiting for removal.
func Prune(s *Service) (removed []Op) {
	if s.RemovedSince != nil {
		s.Pruned = true
		return s.Ops
	}
	var left []Op
	for _, o := range s.Ops {
		if o.MissingSince != nil {
			removed = append(removed, o)
		} else {
			left = append(left, o)
		}
	}
	s.Ops = left
	return removed
}

func Sort(ops []Op) {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].Path != ops[j].Path {
			return ops[i].Path < ops[j].Path
		}
		return ops[i].Method < ops[j].Method
	})
}

// Operations is the input expose.Build needs.
func Operations(ops []Op) []expose.Operation {
	out := make([]expose.Operation, len(ops))
	for i, o := range ops {
		out[i] = expose.Operation{
			Operation: spec.Operation{Path: o.Path, Method: o.Method, Params: o.Params},
			Public:    o.Public,
		}
	}
	return out
}

// clean drops parameters without constraints, which say nothing.
func clean(in map[string]spec.Param) map[string]spec.Param {
	var out map[string]spec.Param
	for k, v := range in {
		if v.Kind == "" {
			continue
		}
		if out == nil {
			out = map[string]spec.Param{}
		}
		out[k] = v
	}
	return out
}
