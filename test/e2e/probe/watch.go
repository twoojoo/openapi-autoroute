package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// answer is what one request got. version is empty when the gateway answered.
type answer struct {
	at      time.Duration
	code    int
	version string
	err     error
}

const (
	every = 25 * time.Millisecond
	// edge is how many requests may fail when an endpoint closes: a second.
	edge = int(time.Second / every)
)

// watch sends steady traffic during a rollout. Each path has a kind:
//
//	always   every answer is 200
//	locks    the same for a caller with a token, while the path starts to want
//	         one: Envoy may answer 403 for less than half a second
//	opens    closed, then 200 for good
//	closes   200, then closed for good
//	never    never answered by the service
//
// Whatever the kind, an answer other than 200 from the service means that the
// request went to a version that should not have got it. With a ~ after the
// kind that may happen for a moment, which is measured.
func watch(addr, host string, args []string) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() { <-stop; close(done) }()

	begin := time.Now()
	out := make([]error, len(args))
	var wg sync.WaitGroup
	for i, a := range args {
		kind, path, _ := strings.Cut(a, ":")
		wg.Go(func() {
			var all []answer
			c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
			tick := time.NewTicker(every)
			defer tick.Stop()
			for {
				select {
				case <-done:
					out[i] = judge(kind, path, all)
					return
				case <-tick.C:
				}
				r, _ := http.NewRequest("GET", "http://"+addr+path, nil)
				r.Host = host
				authorize(r)
				res, err := c.Do(r)
				x := answer{at: time.Since(begin), err: err}
				if err == nil {
					_, _ = io.Copy(io.Discard, res.Body)
					res.Body.Close()
					x.code, x.version = res.StatusCode, res.Header.Get("X-Version")
				}
				all = append(all, x)
			}
		})
	}
	wg.Wait()
	return errors.Join(out...)
}

func judge(kind, path string, all []answer) error {
	kind, tolerant := strings.CutSuffix(kind, "~")
	var bad []string
	count := map[string]int{}
	seen, flips, gaps := "", 0, 0
	var first, last time.Duration
	for _, x := range all {
		state := "closed"
		switch {
		case x.err != nil && kind == "closes" && gaps < edge:
			// Envoy may pick a pod that is already gone, when no other is left.
			gaps++
			seen, flips = "closed", max(flips, 2)
			count["no answer"]++
			continue
		case x.err != nil:
			state = "error"
			bad = append(bad, fmt.Sprintf("%.1fs %v", x.at.Seconds(), x.err))
		case x.version != "" && x.code != 200:
			state = fmt.Sprintf("%d-from-%s", x.code, x.version)
			if last = x.at; first == 0 {
				first = x.at
			}
			if tolerant {
				count[state]++
				continue
			}
			bad = append(bad, fmt.Sprintf("%.1fs %s", x.at.Seconds(), state))
		case x.code == 200:
			state = "200-from-" + x.version
		case x.code != 404 && x.code != 401:
			state = fmt.Sprint(x.code)
			if kind == "locks" && x.code == 403 && gaps < edge/2 {
				gaps++
				count[state]++
				continue
			}
			// The last pod of a version can go a moment before its route, and a
			// new route can arrive a moment before its pods.
			if gaps++; kind == "opens" && seen != "open" || gaps <= 5 && kind == "opens" || gaps <= edge && kind == "closes" {
				count[state]++
				continue
			}
			bad = append(bad, fmt.Sprintf("%.1fs %s", x.at.Seconds(), state))
		}
		count[state]++
		open := strings.HasPrefix(state, "200")
		s := "closed"
		if open {
			s = "open"
		}
		if s != seen {
			seen = s
			flips++
			want := map[string][]string{"always": {"open"}, "locks": {"open"}, "opens": {"closed", "open"}, "closes": {"open", "closed"}, "never": {"closed"}}[kind]
			if flips > len(want) || want[flips-1] != s {
				bad = append(bad, fmt.Sprintf("%.1fs %s: unexpectedly %s", x.at.Seconds(), state, s))
			}
		}
	}
	fmt.Printf("%-7s %-16s %v", kind, path, count)
	if first > 0 {
		fmt.Printf(" wrong version for %.1fs", (last - first).Seconds())
		if tolerant && last-first > 3*time.Second {
			bad = append(bad, "for too long")
		}
	}
	fmt.Println()
	if kind == "opens" && seen != "open" || kind == "closes" && seen != "closed" {
		bad = append(bad, "at the end still "+seen)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s %s: %d wrong: %s", kind, path, len(bad), strings.Join(bad[:min(len(bad), 5)], "; "))
	}
	return nil
}
