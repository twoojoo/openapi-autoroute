package spec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const v3 = `
openapi: 3.1.0
servers: [{url: "https://example.com/v2"}]
paths:
  /orders/{id}:
    x-autoroute-expose: true
    parameters: [{$ref: "#/components/parameters/Id"}]
    get: {responses: {200: {description: ok}}}
    delete: {x-autoroute-expose: false}
  /reports/{kind}/{day}:
    get:
      x-autoroute-expose: "yes"
      parameters:
        - {name: kind, in: path, schema: {$ref: "#/components/schemas/Kind"}}
        - {name: day, in: path, schema: {type: string, format: date}}
        - {name: kind, in: query, schema: {type: integer}}
  /plain: {post: {}}
  /elsewhere: {$ref: "https://example.com/x.yaml"}
components:
  parameters: {Id: {name: id, in: path, schema: {type: string, format: uuid}}}
  schemas: {Kind: {type: string, enum: [sales, stock]}}
`

func TestParseV3(t *testing.T) {
	d, err := Parse([]byte(v3))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Operation{}
	for _, o := range d.Operations {
		got[o.Method+" "+o.Path] = o
	}
	if len(got) != 4 {
		t.Fatalf("operations: %v", got)
	}
	is := func(k string, want *bool) {
		t.Helper()
		e := got[k].Expose
		if (e == nil) != (want == nil) || e != nil && *e != *want {
			t.Errorf("%s: expose %v", k, e)
		}
	}
	yes, no := true, false
	is("GET /orders/{id}", &yes)
	is("DELETE /orders/{id}", &no)
	is("GET /reports/{kind}/{day}", &no) // malformed value: private
	is("POST /plain", nil)
	if k := got["GET /orders/{id}"].Params["id"].Kind; k != "uuid" {
		t.Errorf("id: %q", k)
	}
	r := got["GET /reports/{kind}/{day}"].Params
	if r["kind"].Kind != "enum" || len(r["kind"].Enum) != 2 || r["day"].Kind != "date" {
		t.Errorf("params: %v", r)
	}
	w := strings.Join(d.Warnings, "\n")
	for _, s := range []string{`"/v2"`, "x-autoroute-expose must be", "external reference"} {
		if !strings.Contains(w, s) {
			t.Errorf("warnings lack %q: %s", s, w)
		}
	}
}

func TestParseV2(t *testing.T) {
	d, err := Parse([]byte(`{"swagger":"2.0","basePath":"/api/","paths":{"/a/{n}":{"get":{"parameters":[{"name":"n","in":"path","type":"integer"}]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if o := d.Operations[0]; o.Path != "/api/a/{n}" || o.Params["n"].Kind != "integer" {
		t.Errorf("%+v", o)
	}
}

func TestParseRefuses(t *testing.T) {
	for name, doc := range map[string]string{
		"empty": ``, "html": `<html></html>`, "other json": `{"a":1}`, "no paths": `{"openapi":"3.0.0","paths":{}}`,
		"array": `[]`, "loop": `{"openapi":"3.0.0","paths":{"/a":{"$ref":"#/paths/~1a"}}}`, "broken": `{"openapi":`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(v3))
	f.Add([]byte(`{"swagger":"2.0","paths":{"/a":{"get":{}}}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := Parse(b); err == nil && len(d.Operations) == 0 {
			t.Fatal("no operations and no error")
		}
	})
}

func TestFetch(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("other")) }))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("doc")) })
	mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) {
		for range maxBytes>>16 + 1 {
			if _, err := w.Write(make([]byte, 1<<16)); err != nil {
				return
			}
		}
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	f := NewFetcher(2 * time.Second)
	for path, ok := range map[string]bool{"/ok": true, "/same": true, "/away": false, "/missing": false, "/big": false} {
		if _, err := f.Fetch(context.Background(), s.URL+path); (err == nil) != ok {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := NewFetcher(50*time.Millisecond).Fetch(context.Background(), s.URL+"/slow"); err == nil {
		t.Error("no timeout")
	}
}

func TestUnknownFields(t *testing.T) {
	d, err := Parse([]byte(`{"openapi":"3.0.0","paths":{"/a":{"x-autoroute-exposed":true,"get":{"x-autoroute-expsoe":true,"x-other":1}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Operations[0].Expose != nil || len(d.Warnings) != 2 {
		t.Errorf("%+v %q", d.Operations[0], d.Warnings)
	}
}

func TestAccess(t *testing.T) {
	d, err := Parse([]byte(`
openapi: 3.1.0
security: [{oauth: [b, a]}]
paths:
  /inherits: {get: {}}
  /open: {get: {security: []}}
  /path: {x-autoroute-auth: key, x-autoroute-rate-limit: few, get: {security: [{oauth: []}]}, post: {x-autoroute-auth: none, x-autoroute-rate-limit: none}}
  /both: {get: {x-autoroute-auth: {use: [key, ask]}}}
  /bad: {get: {x-autoroute-auth: 7}}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Access{}
	for _, o := range d.Operations {
		got[o.Method+" "+o.Path] = *o.Access
	}
	for k, want := range map[string]Access{
		"GET /inherits": {Declared: true, Any: []map[string][]string{{"oauth": {"a", "b"}}}},
		"GET /open":     {Declared: true},
		"GET /path":     {Declared: true, Direct: true, Any: []map[string][]string{{"key": nil}}, Limit: "few"},
		"POST /path":    {Declared: true, Direct: true, Limit: "none"},
		"GET /both":     {Declared: true, Direct: true, Any: []map[string][]string{{"key": nil, "ask": nil}}},
	} {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("%s: %+v, want %+v", k, got[k], want)
		}
	}
	if got["GET /bad"].Bad == "" || len(d.Warnings) != 1 {
		t.Errorf("bad: %+v, warnings %v", got["GET /bad"], d.Warnings)
	}
}
