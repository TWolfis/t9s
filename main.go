// Command t9s is a terminal UI for Talos Hypervisor.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/TWolfis/t9s/internal/talos"
	"github.com/TWolfis/t9s/internal/ui"
)

type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l = append(*l, v)
		}
	}

	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "t9s:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		opts             talos.Options
		cfg              ui.Config
		nodes, endpoints list
		showVersion      bool
	)

	flag.StringVar(&opts.Talosconfig, "talosconfig", "", "talosconfig `file` (default $TALOSCONFIG, then ~/.talos/config)")
	flag.StringVar(&opts.Context, "context", "", "talosconfig `context` to use")
	flag.Var(&nodes, "n", "`nodes` to show, comma-separated")
	flag.Var(&nodes, "nodes", "same as -n")
	flag.Var(&endpoints, "e", "`endpoints` to connect to, comma-separated")
	flag.Var(&endpoints, "endpoints", "same as -e")
	flag.BoolVar(&cfg.ReadOnly, "readonly", false, "disable start, stop, reboot and delete")
	flag.DurationVar(&cfg.Refresh, "refresh", 2*time.Second, "refresh `interval`")
	flag.StringVar(&cfg.Command, "c", "", "`view` to open first, such as disks")
	flag.BoolVar(&showVersion, "version", false, "print the version")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), "t9s shows the virtual machines, storage and images of Talos Hypervisor hosts.\n\nUsage: t9s [flags]\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg.Version = version()

	if showVersion {
		fmt.Println(cfg.Version)

		return nil
	}

	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}

	if cfg.Refresh < 500*time.Millisecond {
		return fmt.Errorf("-refresh must be at least 500ms")
	}

	opts.Nodes, opts.Endpoints = nodes, endpoints

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sess, err := talos.Connect(ctx, opts)
	if err != nil {
		return err
	}

	if sess.Interactive() {
		if err = sess.Login(ctx); err != nil {
			return fmt.Errorf("log in: %s", talos.Explain(err))
		}
	}

	app := ui.New(ctx, sess, cfg)

	err = app.Run()

	cancel()
	app.Close()

	return err
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}

	return "(devel)"
}
