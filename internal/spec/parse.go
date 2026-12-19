// Package spec downloads OpenAPI documents and reads the few parts that matter
// for routing: paths, methods, path parameters, who may call them and the
// x-autoroute extensions.
package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ExposeKey marks an operation, or a whole path, as public or private.
const ExposeKey = prefix + "expose"

// AuthKey says which providers of the configuration protect an operation, when
// that differs from the security of the document. LimitKey names a profile.
const (
	AuthKey  = prefix + "auth"
	LimitKey = prefix + "rate-limit"
)

// None is the value of AuthKey and LimitKey that asks for nothing.
const None = "none"

const prefix = "x-autoroute-"

var methods = []string{"get", "head", "post", "put", "delete", "options", "trace", "patch"}

// Param narrows what a path parameter can contain. Kind is one of
// config.ParamKinds or "enum".
type Param struct {
	Kind string   `json:"kind,omitempty"`
	Enum []string `json:"enum,omitempty"`
}

type Operation struct {
	Path   string
	Method string // upper case
	// Expose is nil when the document does not say.
	Expose *bool
	Params map[string]Param
	// Access is what the document says about callers.
	Access *Access
}

// Access is who may call an operation and how often, in the words of the
// document. It is kept in the state, so it has to survive JSON unchanged.
type Access struct {
	// Declared is false when the document does not mention authentication.
	Declared bool `json:"declared,omitempty"`
	// Any lists alternatives: names and scopes that are needed together.
	// Declared without alternatives means open to everybody.
	Any []map[string][]string `json:"any,omitempty"`
	// Direct is true when the names are providers and not security schemes.
	Direct bool   `json:"direct,omitempty"`
	Limit  string `json:"limit,omitempty"`
	// Bad says what could not be understood. Such an operation stays closed.
	Bad string `json:"bad,omitempty"`
}

type Document struct {
	Operations []Operation
	// Warnings lists what was skipped, and why.
	Warnings []string
}

type object = map[string]any

// Parse reads Swagger 2.0 and OpenAPI 3.x, in JSON or YAML. A document without
// paths is an error: it is far more likely a broken service than an empty API.
func Parse(b []byte) (*Document, error) {
	var root object
	var err error
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '{' {
		err = json.Unmarshal(t, &root)
	} else {
		err = yaml.Unmarshal(b, &root)
	}
	if err != nil {
		return nil, fmt.Errorf("not valid JSON or YAML: %w", err)
	}
	base := ""
	v3, _ := root["openapi"].(string)
	v2 := fmt.Sprint(root["swagger"])
	switch {
	case strings.HasPrefix(v3, "3."):
	case v2 == "2.0" || v2 == "2":
		base, _ = root["basePath"].(string)
		base = strings.TrimSuffix(base, "/")
	default:
		return nil, errors.New("not an OpenAPI 3.x or Swagger 2.0 document")
	}
	paths, _ := root["paths"].(object)
	doc := &Document{}
	if b := serverPath(root); b != "" {
		doc.warn("servers: the base path %q is not added to the routes", b)
	}
	for _, p := range sortedKeys(paths) {
		if !strings.HasPrefix(p, "/") {
			continue // x- extensions
		}
		item, err := resolve(root, paths[p])
		if err != nil {
			doc.warn("%s: skipped, %v", p, err)
			continue
		}
		shared, err := params(root, item["parameters"])
		if err != nil {
			doc.warn("%s: skipped, %v", p, err)
			continue
		}
		doc.unknown(p, item)
		itemAccess := access(root, Access{}, "security")
		itemAccess = access(item, itemAccess, "")
		itemExpose, err := expose(item)
		if err != nil {
			doc.warn("%s: treated as private, %v", p, err)
		}
		for _, m := range methods {
			raw, ok := item[m]
			if !ok {
				continue
			}
			at := strings.ToUpper(m) + " " + base + p
			op, ok := raw.(object)
			if !ok {
				doc.warn("%s: skipped, not an object", at)
				continue
			}
			o := Operation{Path: base + p, Method: strings.ToUpper(m), Expose: itemExpose, Params: map[string]Param{}}
			for k, v := range shared {
				o.Params[k] = v
			}
			own, err := params(root, op["parameters"])
			if err != nil {
				// The operation still exists, so it must still shadow others.
				doc.warn("%s: path parameters ignored, %v", at, err)
			}
			for k, v := range own {
				o.Params[k] = v
			}
			doc.unknown(at, op)
			e, err := expose(op)
			if err != nil {
				doc.warn("%s: treated as private, %v", at, err)
			}
			if e != nil {
				o.Expose = e
			}
			a := access(op, itemAccess, "security")
			if a.Bad != "" {
				doc.warn("%s: %s", at, a.Bad)
			}
			o.Access = &a
			doc.Operations = append(doc.Operations, o)
		}
	}
	if len(doc.Operations) == 0 {
		return nil, errors.New("the document has no operations")
	}
	return doc, nil
}

// serverPath returns the base path of the first server, if it has one. It is
// only reported: many documents list public addresses there, which say nothing
// about the paths the service itself answers on.
func serverPath(root object) string {
	servers, _ := root["servers"].([]any)
	if len(servers) == 0 {
		return ""
	}
	first, _ := servers[0].(object)
	raw, _ := first["url"].(string)
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(u.Path, "/")
}

func (d *Document) warn(f string, a ...any) { d.Warnings = append(d.Warnings, fmt.Sprintf(f, a...)) }

// unknown reports fields that look like ours but are not: most likely typing
// mistakes, which would otherwise go unnoticed.
func (d *Document) unknown(at string, o object) {
	for _, k := range sortedKeys(o) {
		if strings.HasPrefix(strings.ToLower(k), prefix) && k != ExposeKey && k != AuthKey && k != LimitKey {
			d.warn("%s: unknown field %s ignored, only %s, %s and %s exist", at, k, ExposeKey, AuthKey, LimitKey)
		}
	}
}

// expose returns false, not nil, for a malformed value: when in doubt, private.
func expose(o object) (*bool, error) {
	v, ok := o[ExposeKey]
	if !ok {
		return nil, nil
	}
	b, ok := v.(bool)
	if !ok {
		return new(bool), fmt.Errorf("%s must be true or false, got %v", ExposeKey, v)
	}
	return &b, nil
}

// access reads what an object says about callers, on top of what applies
// around it. The extension wins over the standard field, wherever each is.
func access(o object, around Access, standard string) Access {
	a := around
	if raw, ok := o[standard]; ok && standard != "" && !a.Direct {
		a.Declared, a.Any, a.Bad = true, nil, ""
		list, ok := raw.([]any)
		if !ok {
			a.Bad = "security must be a list"
		}
		for _, r := range list {
			m, ok := r.(object)
			if !ok {
				a.Bad = "security must list objects"
				continue
			}
			need := map[string][]string{}
			for name, v := range m {
				scopes, ok := texts(v)
				if !ok {
					a.Bad = fmt.Sprintf("security: the scopes of %s must be a list of strings", name)
				}
				need[name] = scopes
			}
			a.Any = append(a.Any, need)
		}
		if len(a.Any) == 1 && len(a.Any[0]) == 0 {
			a.Any = nil // "{}" alone is another way to say nobody is asked
		}
	}
	if raw, ok := o[AuthKey]; ok {
		a.Declared, a.Direct, a.Any, a.Bad = true, true, nil, ""
		use, scopes := raw, []string(nil)
		if m, isObject := raw.(object); isObject {
			use = m["use"]
			if v, has := m["scopes"]; has {
				if scopes, ok = texts(v); !ok {
					a.Bad = AuthKey + ": scopes must be a list of strings"
				}
			}
			for _, k := range sortedKeys(m) {
				if k != "use" && k != "scopes" {
					a.Bad = fmt.Sprintf("%s: unknown field %q", AuthKey, k)
				}
			}
		}
		names, ok := texts(use)
		if s, isText := use.(string); isText {
			names, ok = []string{s}, s != ""
		}
		switch {
		case !ok || len(names) == 0:
			a.Bad = AuthKey + " must name a provider, or be " + None
		case len(names) == 1 && names[0] == None:
			if len(scopes) > 0 {
				a.Bad = AuthKey + ": scopes need a provider"
			}
		default:
			need := map[string][]string{}
			for _, n := range names {
				need[n] = nil
			}
			need[names[0]] = scopes
			if len(names) > 1 && len(scopes) > 0 {
				a.Bad = AuthKey + ": scopes are allowed with one provider only"
			}
			a.Any = []map[string][]string{need}
		}
	}
	if raw, ok := o[LimitKey]; ok {
		if a.Limit, ok = raw.(string); !ok || a.Limit == "" {
			a.Bad = LimitKey + " must name a profile, or be " + None
		}
	}
	return a
}

// texts reads a list of strings, sorted. An empty one is nil, as after JSON.
func texts(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, e := range list {
		s, ok := e.(string)
		if !ok || s == "" {
			return nil, false
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out, true
}

func params(root object, raw any) (map[string]Param, error) {
	list, _ := raw.([]any)
	out := map[string]Param{}
	for _, r := range list {
		p, err := resolve(root, r)
		if err != nil {
			return out, err
		}
		if p["in"] != "path" {
			continue
		}
		name, _ := p["name"].(string)
		schema := p // Swagger 2.0 puts type and format on the parameter
		if s, ok := p["schema"]; ok {
			if schema, err = resolve(root, s); err != nil {
				return out, err
			}
		}
		out[name] = paramKind(schema)
	}
	return out, nil
}

func paramKind(s object) Param {
	if enum, ok := s["enum"].([]any); ok && len(enum) > 0 {
		p := Param{Kind: "enum"}
		for _, e := range enum {
			v := fmt.Sprint(e)
			if e == nil || v == "" || url.PathEscape(v) != v {
				return Param{}
			}
			p.Enum = append(p.Enum, v)
		}
		return p
	}
	t, _ := s["type"].(string)
	f, _ := s["format"].(string)
	switch {
	case t == "integer", t == "number", t == "boolean":
		return Param{Kind: t}
	case t == "string" && (f == "uuid" || f == "date"):
		return Param{Kind: f}
	}
	return Param{}
}

// resolve follows references inside the document. External ones are refused:
// following them would let a document make the controller fetch any address.
func resolve(root object, v any) (object, error) {
	for range 16 {
		o, ok := v.(object)
		if !ok {
			return nil, errors.New("expected an object")
		}
		ref, ok := o["$ref"].(string)
		if !ok {
			return o, nil
		}
		ptr, ok := strings.CutPrefix(ref, "#/")
		if !ok {
			return nil, fmt.Errorf("external reference %q", ref)
		}
		v = root
		for _, k := range strings.Split(ptr, "/") {
			if u, err := url.PathUnescape(k); err == nil {
				k = u
			}
			k = strings.NewReplacer("~1", "/", "~0", "~").Replace(k)
			m, ok := v.(object)
			if !ok || m[k] == nil {
				return nil, fmt.Errorf("unresolved reference %q", ref)
			}
			v = m[k]
		}
	}
	return nil, errors.New("references nested too deeply")
}

func sortedKeys(m object) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
