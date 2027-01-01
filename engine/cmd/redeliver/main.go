package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/runner"
)

const (
	exitOK    = 0
	exitFail  = 1
	exitSetup = 2

	defaultRunTimeout = 30 * time.Second
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: usage: redeliver run -c <config.yaml> [--runs N] [--seed N] [--faults]")
		return exitSetup
	}

	switch args[0] {
	case "run":
		return runCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q (usage: redeliver run -c <config.yaml> [--runs N] [--seed N] [--faults])\n", args[0])
		return exitSetup
	}
}

func runCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("c", "", "path to redeliver.yaml config file")
	runs := fs.Int("runs", 1, "number of seeded runs to execute")
	seed := fs.Int64("seed", 1, "starting RNG seed for deterministic fault injection")
	faults := fs.Bool("faults", false, "enable deterministic fault injection using the default profile")
	crashEffect := fs.String("crash-effect", "", "effect to crash on (shipment or receipt_email)")
	crashOrder := fs.String("crash-order", "", "order_id to crash on when --crash-effect is set")
	crashWhen := fs.String("crash-when", "", "crash phase (before or after) when --crash-effect is set")
	composeFile := fs.String("compose-file", "", "optional docker compose file path for crash control")
	composeProject := fs.String("compose-project", "", "optional docker compose project name for crash control")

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
	if *runs < 1 {
		fmt.Fprintf(stderr, "error: --runs must be >= 1, got %d\n", *runs)
		return exitSetup
	}

	useFaults := *faults
	faultsExplicit := false
	seedOrRunsExplicit := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "faults":
			faultsExplicit = true
		case "runs", "seed":
			seedOrRunsExplicit = true
		}
	})
	if !faultsExplicit && seedOrRunsExplicit {
		useFaults = true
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

	secret := os.Getenv(cfg.SecretEnv)
	if strings.TrimSpace(secret) == "" {
		fmt.Fprintf(stderr, "config error: environment variable %q is not set\n", cfg.SecretEnv)
		return exitSetup
	}

	var crashOpts *runner.CrashOptions
	if *crashEffect != "" || *crashOrder != "" || *crashWhen != "" || *composeFile != "" || *composeProject != "" {
		spec := crash.Spec{
			Effect:  *crashEffect,
			OrderID: *crashOrder,
			When:    *crashWhen,
		}
		if err := spec.Validate(); err != nil {
			fmt.Fprintf(stderr, "crash config error: %v\n", err)
			return exitSetup
		}
		crashOpts = &runner.CrashOptions{
			Spec: spec,
			Controller: &crash.ComposeController{
				Service:     cfg.CrashService,
				ComposeFile: *composeFile,
				Project:     *composeProject,
			},
		}
	}

	if !useFaults {
		ctx, cancel := context.WithTimeout(context.Background(), defaultRunTimeout)
		defer cancel()

		res, err := runner.RunClean(ctx, cfg, events, secret, runner.Options{Crash: crashOpts})
		if err != nil {
			fmt.Fprintf(stderr, "run error: %v\n", err)
			return exitSetup
		}
		if !res.Passed {
			printFailures(stderr, 0, res.RuleResults)
			return exitFail
		}
		fmt.Fprintf(stdout, "clean run ok: events=%d deliveries=%d unique_effects=%d\n",
			res.EventsSent, len(res.Deliveries), len(res.UniqueEffects))
		return exitOK
	}

	profile := plan.DefaultProfile()
	failedRuns := 0
	for i := 0; i < *runs; i++ {
		runSeed := *seed + int64(i)
		p, err := plan.Generate(events, profile, runSeed)
		if err != nil {
			fmt.Fprintf(stderr, "plan error (seed=%d): %v\n", runSeed, err)
			return exitSetup
		}

		ctx, cancel := context.WithTimeout(context.Background(), defaultRunTimeout)
		res, err := runner.RunPlan(ctx, cfg, events, secret, p, runner.Options{Crash: crashOpts})
		cancel()
		if err != nil {
			fmt.Fprintf(stderr, "run error (seed=%d): %v\n", runSeed, err)
			return exitSetup
		}

		if !res.Passed {
			failedRuns++
			printFailures(stderr, runSeed, res.RuleResults)
		}
	}

	if failedRuns > 0 {
		fmt.Fprintf(stdout, "reliability check FAILED: runs=%d failed=%d start_seed=%d\n", *runs, failedRuns, *seed)
		return exitFail
	}
	fmt.Fprintf(stdout, "reliability check ok: runs=%d passed=%d start_seed=%d\n", *runs, *runs, *seed)
	return exitOK
}

func printFailures(w io.Writer, seed int64, results []rules.Result) {
	for _, r := range rules.Failed(results) {
		fmt.Fprintf(w, "rule failed (seed=%d rules[%d] %s): %s\n", seed, r.RuleIndex, r.Type, r.Message)
	}
}
