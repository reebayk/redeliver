package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/reebayk/redeliver/engine/internal/config"
)

const (
	exitOK    = 0
	exitSetup = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: usage: redeliver run -c <config.yaml>")
		return exitSetup
	}

	switch args[0] {
	case "run":
		return runCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q (usage: redeliver run -c <config.yaml>)\n", args[0])
		return exitSetup
	}
}

func runCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("c", "", "path to redeliver.yaml config file")

	if err := fs.Parse(args); err != nil {
		return exitSetup
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return exitSetup
	}
	if *configPath == "" {
		fmt.Fprintln(stderr, "error: missing required flag -c <config.yaml>")
		return exitSetup
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return exitSetup
	}

	events, err := config.LoadEvents(cfg.Events)
	if err != nil {
		fmt.Fprintf(stderr, "events error: %v\n", err)
		return exitSetup
	}

	fmt.Fprintf(stdout, "config ok: target=%s events=%d rules=%d\n", cfg.Target, len(events), len(cfg.Rules))
	return exitOK
}
