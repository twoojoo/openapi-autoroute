package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/kube"
	"github.com/twoojoo/openapi-autoroute/internal/server"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

func run(ctx context.Context, args []string) error {
	var c common
	f := flags("run", &c)
	f.StringVar(&c.config, "config", "/etc/openapi-autoroute/config.yaml", "configuration file, read again at every cycle")
	listen := f.String("listen", ":8080", "address for /healthz, /readyz and /metrics")
	elect := f.Bool("leader-elect", false, "use a lease, to run more than one replica")
	if err := parse(f, args); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg, err := config.Load(c.config)
	if err != nil {
		return err
	}
	cluster, err := connect(c)
	if err != nil {
		return err
	}

	srv := server.New()
	hs := &http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	}()
	defer hs.Close()

	log.Info("starting", "version", version, "mode", cfg.Mode, "services", len(cfg.Services), "interval", cfg.Interval.Std().String())
	l := &loop{log: log, srv: srv, file: c.config, cfg: cfg, cluster: cluster, instance: c.instance, last: map[string]string{},
		changes: cluster.Changes(), memory: engine.NewMemory()}
	if *elect {
		id, err := os.Hostname()
		if err != nil {
			return err
		}
		cluster.Lead(ctx, id, l.run)
		if ctx.Err() == nil {
			return errors.New("leadership lost")
		}
	} else {
		l.run(ctx)
	}
	if cause := context.Cause(ctx); !errors.Is(cause, context.Canceled) {
		return cause
	}
	log.Info("stopped, the routes stay in place")
	return nil
}

func connect(c common) (*kube.Cluster, error) {
	rc, ns, err := kube.Config(c.kubeconfig, c.context)
	if err != nil {
		return nil, err
	}
	if c.namespace != "" {
		ns = c.namespace
	}
	return kube.New(rc, ns, c.instance)
}

type loop struct {
	log      *slog.Logger
	srv      *server.Server
	file     string
	cfg      *config.Config
	cluster  engine.Cluster
	observer *engine.ReadOnly
	instance string
	last     map[string]string // what was already logged, per service
	changes  <-chan struct{}
	memory   *engine.Memory
	again    time.Duration // when something is half way
}

// calm groups the events of one moment into one cycle.
const calm = 200 * time.Millisecond

func (l *loop) run(ctx context.Context) {
	l.srv.Leading()
	var full time.Time
	for {
		quick := time.Since(full) < l.cfg.Interval.Std()
		start := time.Now()
		if !quick {
			l.reload()
			full = start
		}
		l.cycle(ctx, quick)
		took := time.Since(start)
		l.srv.Took(took)

		next := time.Until(full.Add(l.cfg.Interval.Std()))
		if l.again > 0 {
			next = min(next, max(l.again, took))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		case <-l.changes:
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(calm, took)): // never busy more than half of the time
			}
			select {
			case <-l.changes: // seen by the cycle about to start
			default:
			}
		}
	}
}

// reload keeps the previous configuration when the file is broken.
func (l *loop) reload() {
	cfg, err := config.Load(l.file)
	l.srv.ConfigOK(err == nil)
	if err != nil {
		l.once("", "config", "configuration is invalid, the previous one stays in use", err.Error())
		return
	}
	l.once("", "config", "", "")
	l.cfg = cfg
}

func (l *loop) cycle(ctx context.Context, quick bool) {
	l.again = 0
	cluster := l.cluster
	if l.cfg.Mode == config.ModeObserve {
		if l.observer == nil {
			l.observer = &engine.ReadOnly{Cluster: l.cluster}
		}
		cluster = l.observer
	} else {
		l.observer = nil
	}
	fetcher := spec.NewFetcher(l.cfg.Timeout.Std())
	e := &engine.Engine{
		Cluster: cluster, Instance: l.instance, Now: time.Now, Quick: quick, Memory: l.memory,
		FetchPod: func(ctx context.Context, s config.Service, address string) ([]byte, error) {
			return fetcher.FetchFrom(ctx, s.SpecURL(), address)
		},
		Fetch: func(ctx context.Context, s config.Service) ([]byte, error) { return fetcher.Fetch(ctx, s.SpecURL()) },
	}
	rs, err := e.Cycle(ctx, l.cfg)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		l.log.Error("cycle failed", "error", err)
		l.srv.Beat(l.cfg.Interval.Std())
		return
	}
	for _, r := range rs {
		l.report(r)
		if r.Again > 0 && l.observer == nil && (l.again == 0 || r.Again < l.again) {
			l.again = r.Again
		}
	}
	l.srv.Observe(rs, l.cfg.Interval.Std())
}

func (l *loop) report(r engine.Result) {
	if r.Err == nil && len(r.Added)+len(r.Dropped) > 0 {
		msg := "routes updated"
		if l.cfg.Mode == config.ModeObserve {
			msg = "routes would change"
		}
		detail := strings.Join(r.Added, "\n") + "\x00" + strings.Join(r.Dropped, "\n")
		if l.cfg.Mode != config.ModeObserve || l.last[r.Service+"/diff"] != detail {
			l.log.Info(msg, "service", r.Service, "added", append([]string{}, r.Added...), "removed", append([]string{}, r.Dropped...))
		}
		l.last[r.Service+"/diff"] = detail
	}
	text := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	l.once(r.Service, "spec", "document not usable, the routes stay as they are", text(r.SpecErr))
	l.once(r.Service, "error", "update failed", text(r.Err))
	l.once(r.Service, "rejected", "the gateway refused a route or a policy", strings.Join(r.Rejected, "; "))
	held := ""
	if r.Held {
		held = "too many operations disappeared at once: check the document, then run prune to confirm"
	}
	l.once(r.Service, "held", "removals suspended", held)
	if l.last[r.Service+"/rollout"] != r.Rollout {
		l.last[r.Service+"/rollout"] = r.Rollout
		if r.Rollout == "" {
			l.log.Info("one version left", "service", r.Service)
		} else {
			l.log.Info("several versions running", "service", r.Service, "versions", r.Rollout, "pinned", len(r.Pinned))
		}
	}
	l.once(r.Service, "settling", "the document became more permissive, waiting for it to settle", strings.Join(r.Settling, "; "))
	var skipped []string
	for _, s := range r.Skipped {
		skipped = append(skipped, strings.TrimSpace(s.Method+" "+s.Template)+": "+s.Reason)
	}
	l.once(r.Service, "skipped", "public operations not published", strings.Join(skipped, "; "))
	l.once(r.Service, "warnings", "warnings", strings.Join(r.Warnings, "; "))
}

// once logs a condition when it appears or changes, not at every cycle.
func (l *loop) once(service, kind, msg, detail string) {
	k := service + "/" + kind
	if l.last[k] == detail {
		return
	}
	l.last[k] = detail
	if detail == "" {
		l.log.Info("solved", "service", service, "kind", kind)
		return
	}
	l.log.Warn(msg, "service", service, "detail", detail)
}
