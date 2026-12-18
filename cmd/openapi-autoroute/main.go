// Command openapi-autoroute publishes the operations listed in OpenAPI
// documents as Gateway API HTTPRoutes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

var version = "dev"

const usage = `openapi-autoroute publishes OpenAPI operations as Gateway API HTTPRoutes.

Usage:
  openapi-autoroute run      --config FILE            keep the routes in sync
  openapi-autoroute plan     --config FILE [flags]    show what would be routed
  openapi-autoroute validate --config FILE            check the configuration
  openapi-autoroute prune    --service NAME [flags]   confirm pending removals
  openapi-autoroute version

Run a command with -h to see its flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := command(ctx, os.Args[1:], os.Stdout)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func command(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return errors.New("a command is required")
	}
	switch args[0] {
	case "run":
		return run(ctx, args[1:])
	case "plan":
		return plan(ctx, args[1:], out)
	case "validate":
		return validate(args[1:], out)
	case "prune":
		return prune(ctx, args[1:], out)
	case "version", "--version":
		fmt.Fprintln(out, version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q, see openapi-autoroute help", args[0])
}

type common struct {
	config, kubeconfig, context, namespace, instance string
}

func flags(name string, c *common) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.StringVar(&c.kubeconfig, "kubeconfig", "", "kubeconfig file (default: in-cluster, then the usual locations)")
	f.StringVar(&c.context, "context", "", "kubeconfig context")
	f.StringVar(&c.namespace, "namespace", "", "namespace holding the state (default: the current one)")
	f.StringVar(&c.instance, "instance", "default", "name that separates several installations in one cluster")
	return f
}

func parse(f *flag.FlagSet, args []string) error {
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	return nil
}
