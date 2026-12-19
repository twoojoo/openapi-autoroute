package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/engine"
	"github.com/twoojoo/openapi-autoroute/internal/expose"
	"github.com/twoojoo/openapi-autoroute/internal/policy"
	"github.com/twoojoo/openapi-autoroute/internal/route"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
	"github.com/twoojoo/openapi-autoroute/internal/state"
)

func validate(args []string, out io.Writer) error {
	var c common
	f := flags("validate", &c)
	f.StringVar(&c.config, "config", "", "configuration file")
	if err := parse(f, args); err != nil {
		return err
	}
	cfg, err := config.Load(c.config)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "valid: %d services\n", len(cfg.Services))
	return nil
}

type files map[string]string

func (f files) String() string { return "" }
func (f files) Set(v string) error {
	name, file, ok := strings.Cut(v, "=")
	if !ok || name == "" || file == "" {
		return errors.New("use SERVICE=FILE")
	}
	f[name] = file
	return nil
}

func plan(ctx context.Context, args []string, out io.Writer) error {
	var c common
	f := flags("plan", &c)
	f.StringVar(&c.config, "config", "", "configuration file")
	specs := files{}
	f.Var(specs, "spec", "read the document of a service from a local file, as SERVICE=FILE (repeatable)")
	live := f.Bool("live", false, "compare with the cluster, without changing it")
	format := f.String("o", "table", "output: table or yaml")
	if err := parse(f, args); err != nil {
		return err
	}
	if *format != "table" && *format != "yaml" {
		return fmt.Errorf("unknown output %q", *format)
	}
	cfg, err := config.Load(c.config)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, s := range cfg.Services {
		known[s.Name] = true
	}
	for n := range specs {
		if !known[n] {
			return fmt.Errorf("--spec: no service named %q in the configuration", n)
		}
	}
	ro := &engine.ReadOnly{}
	if *live {
		cluster, err := connect(c)
		if err != nil {
			return err
		}
		ro.Cluster = cluster
	}
	fetcher := spec.NewFetcher(cfg.Timeout.Std())
	e := &engine.Engine{Cluster: ro, Instance: c.instance, Now: time.Now,
		FetchPod: func(ctx context.Context, s config.Service, address string) ([]byte, error) {
			if file, ok := specs[s.Name]; ok {
				return os.ReadFile(file)
			}
			return fetcher.FetchFrom(ctx, s.SpecURL(), address)
		},
		Fetch: func(ctx context.Context, s config.Service) ([]byte, error) {
			if file, ok := specs[s.Name]; ok {
				return os.ReadFile(file)
			}
			return fetcher.Fetch(ctx, s.SpecURL())
		}}
	rs, err := e.Cycle(ctx, cfg)
	if err != nil {
		return err
	}
	if *format == "yaml" {
		if err := printYAML(out, rs); err != nil {
			return err
		}
	} else {
		printTable(out, rs, *live)
	}
	for _, r := range rs {
		if r.Err != nil || r.SpecErr != nil {
			return errors.New("some services could not be planned")
		}
	}
	return nil
}

func printYAML(out io.Writer, rs []engine.Result) error {
	for _, r := range rs {
		if err := errors.Join(r.SpecErr, r.Err); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", r.Service, err)
		}
		for _, o := range r.Policies {
			b, err := yaml.Marshal(map[string]any{
				"apiVersion": route.PolicyVersion, "kind": o.Kind,
				"metadata": map[string]any{"name": o.Name, "namespace": o.Namespace, "labels": o.Labels},
				"spec":     o.Spec,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "---\n%s", b)
		}
		for _, rt := range r.Routes {
			b, err := yaml.Marshal(map[string]any{
				"apiVersion": rt.APIVersion, "kind": rt.Kind,
				"metadata": map[string]any{"name": rt.Name, "namespace": rt.Namespace, "labels": rt.Labels, "annotations": rt.Annotations},
				"spec":     rt.Spec,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "---\n%s", b)
		}
	}
	return nil
}

func printTable(out io.Writer, rs []engine.Result, live bool) {
	for _, r := range rs {
		fmt.Fprintf(out, "%s (namespace %s): %d matches in %d routes, %d not published\n", r.Service, r.Namespace, len(r.Endpoints), len(r.Routes), len(r.Skipped))
		if r.Rollout != "" {
			fmt.Fprintf(out, "  rollout %s\n", r.Rollout)
		}
		if r.Removed {
			fmt.Fprintf(out, "  ! no longer in the configuration, %d operations waiting for removal\n", r.Pending)
		}
		if r.SpecErr != nil {
			fmt.Fprintf(out, "  ! document not usable: %v\n", r.SpecErr)
		}
		if r.Err != nil {
			fmt.Fprintf(out, "  ! %v\n", r.Err)
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		for _, e := range r.Endpoints {
			m := e.Method
			if m == "" {
				m = "*"
			}
			to := ""
			if vs := r.Pinned[route.Key(e)]; len(vs) > 0 {
				to = "\tonly version " + strings.Join(vs, ", ")
			}
			if len(r.Policies) > 0 {
				to = "\t" + access(e.Policy) + to
			}
			fmt.Fprintf(w, "  %s\t%s\t%s%s\n", m, strings.TrimPrefix(e.Template, "extra:"), e.Type, to)
		}
		for _, rt := range r.Routes {
			if route.IsDeny(rt) {
				for _, m := range slices.Sorted(maps.Keys(route.Matches(rt))) {
					method, path, _ := strings.Cut(m, " ")
					fmt.Fprintf(w, "  %s\t%s\t%s\n", method, path, "everything else")
				}
			}
		}
		for _, s := range r.Skipped {
			fmt.Fprintf(w, "  SKIPPED\t%s\t%s\n", strings.TrimSpace(s.Method+" "+s.Template), s.Reason)
		}
		w.Flush()
		for _, m := range r.Warnings {
			fmt.Fprintf(out, "  ! %s\n", m)
		}
		for _, m := range r.Rejected {
			fmt.Fprintf(out, "  ! refused by the gateway: %s\n", m)
		}
		if r.Held {
			fmt.Fprintf(out, "  ! %d operations disappeared at once: removal suspended until prune\n", r.Pending)
		} else if r.Pending > 0 && !r.Removed {
			fmt.Fprintf(out, "  ! %d operations missing from the document, waiting for removal\n", r.Pending)
		}
		for _, o := range r.Settling {
			fmt.Fprintf(out, "  ! %s: the document became more permissive, waiting for it to settle\n", o)
		}
		if live {
			for _, m := range r.Added {
				fmt.Fprintf(out, "  + %s\n", m)
			}
			for _, m := range r.Dropped {
				fmt.Fprintf(out, "  - %s\n", m)
			}
			if !r.Changed {
				fmt.Fprintln(out, "  no changes")
			}
		}
	}
}

// access describes who may call an endpoint, and how often.
func access(p expose.Policy) string {
	out := "open"
	if p.Auth != "" {
		out = policy.DecodeAuth(p.Auth).Names()
	}
	if p.Limit != "" {
		out += ", limit " + policy.DecodeLimit(p.Limit).String()
	}
	return out
}

func prune(ctx context.Context, args []string, out io.Writer) error {
	var c common
	f := flags("prune", &c)
	service := f.String("service", "", "service whose missing operations should be removed now")
	yes := f.Bool("yes", false, "apply: without it the command only lists them")
	if err := parse(f, args); err != nil {
		return err
	}
	if *service == "" {
		return errors.New("--service is required")
	}
	cluster, err := connect(c)
	if err != nil {
		return err
	}
	states, err := cluster.States(ctx)
	if err != nil {
		return err
	}
	s, ok := states[*service]
	if !ok {
		return fmt.Errorf("no state for service %q in this namespace and instance", *service)
	}
	removed := state.Prune(&s)
	if len(removed) == 0 && !s.Pruned {
		fmt.Fprintln(out, "nothing to remove")
		return nil
	}
	for _, o := range removed {
		if o.Public {
			fmt.Fprintf(out, "%s %s\n", o.Method, o.Path)
		}
	}
	if !*yes {
		fmt.Fprintln(out, "\nrun again with --yes to remove these routes")
		return nil
	}
	if err := cluster.SaveState(ctx, s); err != nil {
		return err
	}
	fmt.Fprintln(out, "\nconfirmed: the controller removes them at its next cycle")
	return nil
}
