// Command app is the service used by the end-to-end test. It answers every
// request with the path it would route to, decoded and lower-cased like a
// forgiving framework does, and the size of the body. ?sleep=2s delays the
// answer, a WebSocket gets its messages back, and PUT replaces the document.
//
// With VERSION set it behaves like a real service instead: 404 for what is not
// in its document, 403 for what is private there or wants a token, and always its version in a
// header, which tells its answers from those of the gateway. START delays the
// start, BROKEN keeps it from getting ready. With IDP set it is the identity
// provider instead.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"

	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

func main() {
	var mu sync.Mutex
	doc := []byte(`{"openapi":"3.0.0","paths":{}}`)
	if d := os.Getenv("DOC"); d != "" {
		doc = []byte(d)
	}
	version, begin := os.Getenv("VERSION"), time.Now()
	start, _ := time.ParseDuration(os.Getenv("START"))
	time.Sleep(start)
	parsed, _ := spec.Parse(doc)
	echo := websocket.Server{Handler: func(c *websocket.Conn) { _, _ = io.Copy(c, c) }}
	srv := &http.Server{Addr: ":8080"}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Version", version)
		switch {
		case r.URL.Path == "/ready":
			if os.Getenv("BROKEN") != "" || time.Since(begin) < start+time.Second {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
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
		case version != "":
			w.WriteHeader(answer(parsed, r))
		default:
			w.Header().Set("X-Seen-User", r.Header.Get("X-Autoroute-User")+r.Header.Get("X-Autoroute-Client")+r.Header.Get("X-Autoroute-Login")+r.Header.Get("X-User"))
			n, _ := io.Copy(io.Discard, r.Body)
			if d, err := time.ParseDuration(r.URL.Query().Get("sleep")); err == nil {
				time.Sleep(d)
			}
			p, _ := url.PathUnescape(r.URL.EscapedPath())
			fmt.Fprintf(w, "%s %s %d", r.Method, strings.ToLower(p), n)
		}
	})
	if os.Getenv("IDP") != "" {
		srv.Handler = idp()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		close(done)
	}()
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-done
}

var param = regexp.MustCompile(`\{[^{}]*\}`)

// answer prefers literal segments, like most frameworks.
func answer(d *spec.Document, r *http.Request) int {
	code, params := http.StatusNotFound, 0
	for _, o := range d.Operations {
		re := "^" + param.ReplaceAllString(o.Path, "[^/]+") + "$"
		n := strings.Count(o.Path, "{")
		if ok, _ := regexp.MatchString(re, r.URL.Path); !ok || o.Method != r.Method || code != http.StatusNotFound && n >= params {
			continue
		}
		code, params = http.StatusForbidden, n
		anonymous := o.Access == nil || len(o.Access.Any) == 0 || r.Header.Get("Authorization") != ""
		if o.Expose != nil && *o.Expose && anonymous {
			code = http.StatusOK
		}
	}
	return code
}
