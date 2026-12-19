// Package state remembers the operations a service used to have, so that one
// missing from the document is not dropped at once. It has no I/O.
package state

import (
	"reflect"
	"sort"
	"time"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

// guardFloor is the number of removals always allowed at once: on a small API
// a percentage would block ordinary changes.
const guardFloor = 5

// settleReads is the least number of documents in a row that must agree on a
// more permissive version, however long the interval between them.
const settleReads = 3

// Op is a known operation. Private ones are kept too: during a rollout old
// pods may still serve a private path that the new document no longer lists.
type Op struct {
	Path   string                `json:"path"`
	Method string                `json:"method"`
	Params map[string]spec.Param `json:"params,omitempty"`
	Public bool                  `json:"public,omitempty"`
	// Mark is the x-autoroute-expose of the document, nil when absent. It tells a change
	// of the document from one of the configuration.
	Mark *bool `json:"mark,omitempty"`
	// Access is nil when it did not matter at the time of writing.
	Access       *spec.Access `json:"access,omitempty"`
	MissingSince *time.Time   `json:"missingSince,omitempty"`
	// Next is what the document says now, while it is not believed yet.
	Next *Change `json:"next,omitempty"`
}

// Change is a more permissive version of an operation.
type Change struct {
	Public bool                  `json:"public,omitempty"`
	Mark   *bool                 `json:"mark,omitempty"`
	Params map[string]spec.Param `json:"params,omitempty"`
	Access *spec.Access          `json:"access,omitempty"`
	Since  time.Time             `json:"since"`
	Reads  int                   `json:"reads"`
}

type Service struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// Former lists namespaces the service moved from whose routes may still
	// have to be deleted.
	Former []string `json:"former,omitempty"`
	Ops    []Op     `json:"ops"`
	// Policies is true while there may be policies to delete one day.
	Policies bool `json:"policies,omitempty"`
	// Version is the one running alone when Ops was written.
	Version string `json:"version,omitempty"`
	// Versions holds the operations of each one while several are running.
	Versions map[string][]Op `json:"versions,omitempty"`
	// RemovedSince is set when the service left the configuration.
	RemovedSince *time.Time `json:"removedSince,omitempty"`
	// Pruned confirms the removal of a service that left the configuration.
	Pruned bool `json:"pruned,omitempty"`
}

type Policy struct {
	Removal    config.Removal
	MaxPercent int
	// Settle is negative when the document is known to be the current one.
	Settle time.Duration
	// Loosens tells whether the second asks callers for less than the first,
	// or for something else.
	Loosens func(old, fresh spec.Operation) bool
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
	before := map[key]Op{}
	for _, o := range prev {
		before[key{o.Path, o.Method}] = o
	}
	for _, o := range doc {
		k := key{o.Path, o.Method}
		if current[k] {
			continue
		}
		current[k] = true
		fresh := Op{Path: o.Path, Method: o.Method, Params: clean(o.Params), Public: o.Public, Mark: o.Expose, Access: o.Access}
		if old, ok := before[k]; ok && p.Settle >= 0 {
			fresh = settle(old, fresh, now, p)
		}
		next = append(next, fresh)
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
		o.Next = nil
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
	if TooMany(leaving, public, p.MaxPercent) {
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

// TooMany tells whether a share of operations is too large to go at once.
func TooMany(leaving, public, maxPercent int) bool {
	return leaving > guardFloor && leaving*100 > public*maxPercent
}

// settle combines a known operation with its version in a fresh document.
// During a rollout old and new pods answer in turn. Whatever restricts access
// applies at once; whatever widens it waits until the document has said the
// same for long enough. So a revocation cannot be undone by an old pod.
func settle(old, fresh Op, now time.Time, p Policy) Op {
	out, holding := fresh, false
	if fresh.Public && !old.Public && !reflect.DeepEqual(old.Mark, fresh.Mark) {
		out.Public, out.Mark, holding = false, old.Mark, true
	}
	out.Params = map[string]spec.Param{}
	for _, params := range []map[string]spec.Param{old.Params, fresh.Params} {
		for name := range params {
			was, is := old.Params[name], fresh.Params[name]
			// A format narrows what a public operation lets through, and
			// widens what a private one leaves to others.
			tighter := was.Kind == ""
			if !out.Public {
				tighter = is.Kind == ""
			}
			if !reflect.DeepEqual(was, is) && !tighter {
				is, holding = was, true
			}
			out.Params[name] = is
		}
	}
	out.Params = clean(out.Params)
	if out.Public && old.Access != nil && fresh.Access != nil && !reflect.DeepEqual(old.Access, fresh.Access) &&
		p.Loosens(old.operation(), fresh.operation()) {
		a := *old.Access
		a.Limit = fresh.Access.Limit
		out.Access, holding = &a, true
	}
	if !holding {
		return out
	}
	c := Change{Public: fresh.Public, Mark: fresh.Mark, Params: fresh.Params, Access: fresh.Access, Since: now.UTC().Truncate(time.Second), Reads: 1}
	if n := old.Next; n != nil && n.Public == c.Public && reflect.DeepEqual(n.Mark, c.Mark) && reflect.DeepEqual(n.Params, c.Params) && reflect.DeepEqual(n.Access, c.Access) {
		c.Since, c.Reads = n.Since, min(n.Reads+1, settleReads)
	}
	if c.Reads >= settleReads && now.Sub(c.Since) >= p.Settle {
		return fresh
	}
	out.Next = &c
	return out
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
		out[i] = expose.Operation{Operation: o.operation(), Public: o.Public}
	}
	return out
}

func (o Op) operation() spec.Operation {
	return spec.Operation{Path: o.Path, Method: o.Method, Params: o.Params, Expose: o.Mark, Access: o.Access}
}

// From is the reverse of Operations.
func From(ops []expose.Operation) []Op {
	out := make([]Op, len(ops))
	for i, o := range ops {
		out[i] = Op{Path: o.Path, Method: o.Method, Params: clean(o.Params), Public: o.Public, Mark: o.Expose, Access: o.Access}
	}
	Sort(out)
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
