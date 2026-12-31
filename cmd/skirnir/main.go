// Skírnir claims Huginn's runs and carries them out with agent CLIs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/huginn"
	"github.com/progamesigner/skirnir/internal/proc"
	"github.com/progamesigner/skirnir/internal/runner"
)

const defaultConfig = "~/.config/skirnir/config.yaml"

// version is set at build time; a plain `go build` falls back to the module's.
var version = ""

func main() {
	flags := flag.NewFlagSet("skirnir", flag.ContinueOnError)
	path := flags.String("config", defaultConfig, "YAML config file")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "usage: skirnir [-config FILE] serve|check|version\n\n"+
			"  serve    claim attempts and run them until stopped\n"+
			"  check    load the config and print what it serves\n"+
			"  version  print the version\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	// NOTE: flags after the command are not parsed; ignored, they would serve another config
	if flags.NArg() > 1 {
		flags.Usage()
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var err error
	switch flags.Arg(0) {
	case "serve":
		err = serve(*path, log)
	case "check":
		err = check(*path)
	case "version":
		fmt.Println(versionOf())
	default:
		flags.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "skirnir:", err)
		os.Exit(1)
	}
}

func load(path string) (*config.Config, *proc.User, error) {
	c, err := config.Load(config.Expand(path))
	if err != nil {
		return nil, nil, err
	}
	if c.RunAs == "" {
		return c, nil, nil
	}
	if runtime.GOOS != "linux" {
		return nil, nil, errors.New("run_as works on Linux only; run Skírnir under its own account")
	}
	if os.Geteuid() != 0 {
		return nil, nil, errors.New("run_as needs Skírnir to start as root")
	}
	owner, err := proc.Lookup(c.RunAs)
	if err != nil {
		return nil, nil, err
	}
	// NOTE: ~ is root's home here, which the harnesses' user cannot enter
	if err := proc.Reachable(c.WorkspacesPath(), owner); err != nil {
		return nil, nil, fmt.Errorf("workspaces: %w; put them where %s can reach", err, owner.Name)
	}
	return c, owner, nil
}

func check(path string) error {
	c, _, err := load(path)
	if err != nil {
		return err
	}
	if _, err := c.ReadToken(); err != nil {
		return err
	}
	names := make([]string, 0, len(c.Executors))
	for name := range c.Executors {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Printf("%s: %s\n", name, c.Executors[name].Harness)
	}
	fmt.Printf("workspaces: %s\n", c.WorkspacesPath())
	return nil
}

func serve(path string, log *slog.Logger) error {
	c, owner, err := load(path)
	if err != nil {
		return err
	}
	token, err := c.TakeToken()
	if err != nil {
		return err
	}
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// NOTE: a closed terminal would leave harnesses running alone; under nohup Skírnir goes on
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	// NOTE: a second signal then ends Skírnir at once, as it would any program
	context.AfterFunc(ctx, stop)
	log.Info("serving", "huginn", c.BaseURL(), "executors", len(c.Executors), "version", versionOf())
	runner.New(c, huginn.New(c.BaseURL(), token), owner, log).Serve(ctx)
	return nil
}

func versionOf() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "(devel)"
}
