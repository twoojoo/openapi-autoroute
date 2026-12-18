// Command app is the service used by the end-to-end test. It answers every
// request with the path it would route to, decoded and lower-cased like a
// forgiving framework does, and the size of the body. ?sleep=2s delays the
// answer, a WebSocket gets its messages back, and PUT replaces the document.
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
	"time"

	"golang.org/x/net/websocket"
)

func main() {
	var mu sync.Mutex
	doc := []byte(`{"openapi":"3.0.0","paths":{}}`)
	if d := os.Getenv("DOC"); d != "" {
		doc = []byte(d)
	}
	echo := websocket.Server{Handler: func(c *websocket.Conn) { _, _ = io.Copy(c, c) }}
	log.Fatal(http.ListenAndServe(":8080", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Upgrade") != "":
			echo.ServeHTTP(w, r)
		case r.URL.Path == "/openapi.json" && r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			doc = b
			mu.Unlock()
		case r.URL.Path == "/openapi.json":
			mu.Lock()
			b := doc
			mu.Unlock()
			_, _ = w.Write(b)
		default:
			n, _ := io.Copy(io.Discard, r.Body)
			if d, err := time.ParseDuration(r.URL.Query().Get("sleep")); err == nil {
				time.Sleep(d)
			}
			p, _ := url.PathUnescape(r.URL.EscapedPath())
			fmt.Fprintf(w, "%s %s %d", r.Method, strings.ToLower(p), n)
		}
	})))
}
