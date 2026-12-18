// Command app is the service used by the end-to-end test. It answers every
// request with the path it would route to, decoded and lower-cased like a
// forgiving framework does, and lets the test replace its OpenAPI document.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

func main() {
	var mu sync.Mutex
	doc := []byte(`{"openapi":"3.0.0","paths":{}}`)
	if d := os.Getenv("DOC"); d != "" {
		doc = []byte(d)
	}
	log.Fatal(http.ListenAndServe(":8080", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/openapi.json" && r.Method == http.MethodPut:
			doc, _ = io.ReadAll(r.Body)
		case r.URL.Path == "/openapi.json":
			_, _ = w.Write(doc)
		default:
			p, _ := url.PathUnescape(r.URL.EscapedPath())
			fmt.Fprintf(w, "%s %s", r.Method, strings.ToLower(p))
		}
	})))
}
