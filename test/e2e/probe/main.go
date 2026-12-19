// Command probe is the client side of the end-to-end and scale tests.
//
//	probe ws ADDR HOST PATH DURATION      keep a WebSocket busy, fail if it breaks
//	probe gen N                           print a document with about N operations
//	probe mark FILE                       copy a document, marking 3 operations in 4 as public
//	probe check ADDR HOST FILE TIMEOUT    wait until public operations answer 200 and private ones 404
//	probe load ADDR HOST FILE PREFIX TIME measure the latency of the public operations
//	probe watch ADDR HOST KIND:PATH ...   send requests until SIGINT, then judge the answers
//
// With TOKEN set, requests carry it.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(a []string) error {
	switch {
	case len(a) == 5 && a[0] == "ws":
		d, err := time.ParseDuration(a[4])
		if err != nil {
			return err
		}
		return ws(a[1], a[2], a[3], d)
	case len(a) == 2 && a[0] == "gen":
		n, err := strconv.Atoi(a[1])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(gen(n))
	case len(a) == 2 && a[0] == "mark":
		return mark(a[1])
	case len(a) == 5 && a[0] == "check":
		d, err := time.ParseDuration(a[4])
		if err != nil {
			return err
		}
		return check(a[1], a[2], a[3], d)
	case len(a) == 6 && a[0] == "load":
		d, err := time.ParseDuration(a[5])
		if err != nil {
			return err
		}
		return load(a[1], a[2], a[3], a[4], d)
	case len(a) > 3 && a[0] == "watch":
		return watch(a[1], a[2], a[3:])
	}
	return errors.New("see the comment at the top of the source")
}

// authorize adds the token in TOKEN, if there is one.
func authorize(r *http.Request) {
	if t := os.Getenv("TOKEN"); t != "" {
		r.Header.Set("Authorization", "Bearer "+t)
	}
}

func ws(addr, host, path string, d time.Duration) error {
	cfg, err := websocket.NewConfig("ws://"+host+path, "http://"+host)
	if err != nil {
		return err
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	c, err := websocket.NewClient(cfg, conn)
	if err != nil {
		return err
	}
	defer c.Close()
	start, n := time.Now(), 0
	for time.Since(start) < d {
		want, got := fmt.Sprint("message ", n), ""
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if err := websocket.Message.Send(c, want); err != nil {
			return fmt.Errorf("after %s: %w", time.Since(start), err)
		}
		if err := websocket.Message.Receive(c, &got); err != nil || got != want {
			return fmt.Errorf("after %s: got %q: %w", time.Since(start), got, err)
		}
		n++
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Printf("%d messages in %s\n", n, d)
	return nil
}

// gen imitates an ordinary API: collections with private actions next to the
// identifier, which is what makes the expressions long.
func gen(n int) map[string]any {
	on, off := map[string]any{"x-autoroute-expose": true}, map[string]any{}
	paths := map[string]any{}
	for i := range (n + 11) / 12 {
		p := fmt.Sprintf("/api/resource-%03d", i)
		paths[p] = map[string]any{"get": on, "post": off}
		paths[p+"/{id}"] = map[string]any{"get": on, "patch": on, "delete": off}
		paths[p+"/{id}/items"] = map[string]any{"get": on}
		paths[p+"/{id}/items/{itemId}"] = map[string]any{"get": on}
		paths[p+"/{id}/items/bulk-import"] = map[string]any{"get": off}
		for _, w := range []string{"export", "export-all", "statistics-by-month", "recalculate"} {
			paths[p+"/"+w] = map[string]any{"get": off}
		}
	}
	return map[string]any{"openapi": "3.0.0", "paths": paths}
}

func mark(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return err
	}
	paths, _ := doc["paths"].(map[string]any)
	rnd := rand.New(rand.NewSource(1))
	var names []string
	for p := range paths {
		names = append(names, p)
	}
	slices.Sort(names)
	for _, p := range names {
		ops, _ := paths[p].(map[string]any)
		for _, m := range []string{"get", "post", "put", "patch", "delete"} {
			if o, ok := ops[m].(map[string]any); ok {
				o["x-autoroute-expose"] = rnd.Intn(4) != 0
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(doc)
}

type request struct {
	method, path string
	public       bool
}

var param = regexp.MustCompile(`\{[^{}]*\}`)

func requests(file string) ([]request, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	d, err := spec.Parse(b)
	if err != nil {
		return nil, err
	}
	var out []request
	for _, o := range d.Operations {
		path := param.ReplaceAllStringFunc(o.Path, func(s string) string {
			p := o.Params[s[1:len(s)-1]]
			switch p.Kind {
			case "integer", "number":
				return "7"
			case "date":
				return "2030-01-31"
			case "boolean":
				return "true"
			case "enum":
				return url.PathEscape(p.Enum[0])
			}
			return "3f2b8a10-1111-4222-8333-444455556666"
		})
		out = append(out, request{o.Method, path, o.Expose != nil && *o.Expose})
	}
	return out, nil
}

var client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 16}}

func send(addr, host, method, path string) (int, error) {
	r, err := http.NewRequest(method, "http://"+addr+path, nil)
	if err != nil {
		return 0, err
	}
	r.Host = host
	authorize(r)
	res, err := client.Do(r)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode, nil
}

func check(addr, host, file string, limit time.Duration) error {
	rs, err := requests(file)
	if err != nil {
		return err
	}
	start := time.Now()
	for {
		public, private, leaks, wrong := 0, 0, 0, ""
		bad := 0
		for _, r := range rs {
			code, err := send(addr, host, r.method, r.path)
			want := http.StatusNotFound
			if r.public {
				want = http.StatusOK
				public++
			} else {
				private++
			}
			if code != want {
				bad++
				wrong = fmt.Sprintf("%s %s: %d %v", r.method, r.path, code, err)
				if !r.public && code == http.StatusOK {
					leaks++
				}
			}
		}
		if leaks > 0 {
			return fmt.Errorf("%d private operations reachable, for example %s", leaks, wrong)
		}
		if bad == 0 {
			fmt.Printf("%d public answer, %d private do not, after %.1fs\n", public, private, time.Since(start).Seconds())
			return nil
		}
		if time.Since(start) > limit {
			return fmt.Errorf("%d of %d wrong after %s, for example %s", bad, len(rs), limit, wrong)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func load(addr, host, file, prefix string, d time.Duration) error {
	rs, err := requests(file)
	if err != nil {
		return err
	}
	rs = slices.DeleteFunc(rs, func(r request) bool { return !r.public })
	if len(rs) == 0 {
		return errors.New("nothing public")
	}
	var mu sync.Mutex
	var all []time.Duration
	failed := 0
	var wg sync.WaitGroup
	end := time.Now().Add(d)
	for i := range 4 {
		wg.Go(func() {
			rnd := rand.New(rand.NewSource(int64(i)))
			var mine []time.Duration
			wrong := 0
			for time.Now().Before(end) {
				r := rs[rnd.Intn(len(rs))]
				t := time.Now()
				code, err := send(addr, host, r.method, prefix+r.path)
				mine = append(mine, time.Since(t))
				if err != nil || code != http.StatusOK {
					wrong++
				}
			}
			mu.Lock()
			all, failed = append(all, mine...), failed+wrong
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.Sort(all)
	at := func(p float64) time.Duration { return all[int(p*float64(len(all)-1))].Round(time.Microsecond) }
	fmt.Printf("%.0f req/s, p50 %s, p99 %s, %d failed\n", float64(len(all))/d.Seconds(), at(.5), at(.99), failed)
	if failed > 0 {
		return errors.New("requests failed")
	}
	return nil
}
