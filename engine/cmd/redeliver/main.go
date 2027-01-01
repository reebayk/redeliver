package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/demo"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/runner"
	"github.com/reebayk/redeliver/engine/internal/shrink"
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
		fmt.Fprintln(stderr, "error: usage: redeliver <run|replay|serve-demo> ...")
		return exitSetup
	}

	switch args[0] {
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "replay":
		return replayCmd(args[1:], stdout, stderr)
	case "serve-demo":
		return serveDemoCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q (usage: redeliver <run|replay|serve-demo> ...)\n", args[0])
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
	failureOut := fs.String("failure-out", "", "optional path to shrink and write failure.json on first failure")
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

	var (
		crashOpts *runner.CrashOptions
		crashSpec *crash.Spec
	)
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
		crashSpec = &spec
		crashOpts = &runner.CrashOptions{
			Spec: spec,
			Controller: &crash.ComposeController{
				Service:     cfg.CrashService,
				ComposeFile: *composeFile,
				Project:     *composeProject,
			},
		}
	}

	shrinkAndSave := func(failedPlan *plan.Plan, ruleResults []rules.Result) error {
		failed := rules.Failed(ruleResults)
		if len(failed) == 0 {
			return fmt.Errorf("cannot shrink: no failing rule recorded")
		}
		target := shrink.TargetRule{Index: failed[0].RuleIndex, Type: failed[0].Type}
		art, err := shrink.DDMin(
			context.Background(),
			failedPlan,
			target,
			crashSpec,
			func(_ context.Context, cand *plan.Plan) ([]rules.Result, error) {
				tCtx, cancel := context.WithTimeout(context.Background(), defaultRunTimeout)
				defer cancel()
				res, err := runner.RunPlan(tCtx, cfg, events, secret, cand, runner.Options{Crash: crashOpts})
				if err != nil {
					return nil, err
				}
				return res.RuleResults, nil
			},
			shrink.DefaultRetries,
		)
		if err != nil {
			return fmt.Errorf("shrink failure: %w", err)
		}
		if err := shrink.SaveArtifact(*failureOut, art); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "shrunk failure: %d -> %d faults (reproduced %d/%d), saved %s\n",
			len(art.OriginalPlan.Faults), len(art.MinimizedPlan.Faults),
			art.Reproduced.Hits, art.Reproduced.Trials, *failureOut)
		return nil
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
			if *failureOut != "" {
				if err := shrinkAndSave(res.Plan, res.RuleResults); err != nil {
					fmt.Fprintf(stderr, "shrink error: %v\n", err)
					return exitSetup
				}
			}
			return exitFail
		}
		fmt.Fprintf(stdout, "clean run ok: events=%d deliveries=%d unique_effects=%d\n",
			res.EventsSent, len(res.Deliveries), len(res.UniqueEffects))
		return exitOK
	}

	profile := plan.DefaultProfile()
	failedRuns := 0
	var (
		firstFailedPlan    *plan.Plan
		firstFailedResults []rules.Result
	)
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
			if firstFailedPlan == nil {
				firstFailedPlan = p
				firstFailedResults = res.RuleResults
			}
			printFailures(stderr, runSeed, res.RuleResults)
		}
	}

	if failedRuns > 0 {
		if *failureOut != "" {
			if err := shrinkAndSave(firstFailedPlan, firstFailedResults); err != nil {
				fmt.Fprintf(stderr, "shrink error: %v\n", err)
				return exitSetup
			}
		}
		fmt.Fprintf(stdout, "reliability check FAILED: runs=%d failed=%d start_seed=%d\n", *runs, failedRuns, *seed)
		return exitFail
	}
	fmt.Fprintf(stdout, "reliability check ok: runs=%d passed=%d start_seed=%d\n", *runs, *runs, *seed)
	return exitOK
}

func replayCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("c", "", "path to redeliver.yaml config file")
	filePath := fs.String("file", "", "path to saved failure.json artifact")
	composeFile := fs.String("compose-file", "", "optional docker compose file path for crash replay")
	composeProject := fs.String("compose-project", "", "optional docker compose project name for crash replay")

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
	if *filePath == "" {
		fmt.Fprintln(stderr, "error: missing required flag --file <failure.json>")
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

	secret := os.Getenv(cfg.SecretEnv)
	if strings.TrimSpace(secret) == "" {
		fmt.Fprintf(stderr, "config error: environment variable %q is not set\n", cfg.SecretEnv)
		return exitSetup
	}

	art, err := shrink.LoadArtifact(*filePath)
	if err != nil {
		fmt.Fprintf(stderr, "artifact error: %v\n", err)
		return exitSetup
	}

	eventSet := make(map[string]struct{}, len(events))
	for _, ev := range events {
		eventSet[ev.ID] = struct{}{}
	}
	for _, id := range art.MinimizedPlan.Events {
		if _, ok := eventSet[id]; !ok {
			fmt.Fprintf(stderr, "artifact error: minimized_plan references event %q missing from %q\n", id, cfg.Events)
			return exitSetup
		}
	}
	if art.TargetRule.Index >= len(cfg.Rules) {
		fmt.Fprintf(stderr, "artifact error: target_rule index %d out of range for %d configured rules\n",
			art.TargetRule.Index, len(cfg.Rules))
		return exitSetup
	}
	if cfg.Rules[art.TargetRule.Index].Type != art.TargetRule.Type {
		fmt.Fprintf(stderr, "artifact error: target_rule [%d] type %q does not match config rule type %q\n",
			art.TargetRule.Index, art.TargetRule.Type, cfg.Rules[art.TargetRule.Index].Type)
		return exitSetup
	}

	var crashOpts *runner.CrashOptions
	if art.Crash != nil {
		crashOpts = &runner.CrashOptions{
			Spec: *art.Crash,
			Controller: &crash.ComposeController{
				Service:     cfg.CrashService,
				ComposeFile: *composeFile,
				Project:     *composeProject,
			},
		}
	} else if *composeFile != "" || *composeProject != "" {
		fmt.Fprintln(stderr, "crash config error: --compose-file/--compose-project cannot be used when failure artifact has no crash spec")
		return exitSetup
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRunTimeout)
	defer cancel()

	res, err := runner.RunPlan(ctx, cfg, events, secret, art.MinimizedPlan, runner.Options{Crash: crashOpts})
	if err != nil {
		fmt.Fprintf(stderr, "replay error: %v\n", err)
		return exitSetup
	}

	if !res.Passed {
		printFailures(stderr, art.Seed, res.RuleResults)
		targetReproduced := false
		for _, r := range rules.Failed(res.RuleResults) {
			if r.RuleIndex == art.TargetRule.Index && r.Type == art.TargetRule.Type {
				targetReproduced = true
				break
			}
		}
		if targetReproduced {
			fmt.Fprintf(stdout, "replay reproduced failure: seed=%d target=[%d] %s faults=%d\n",
				art.Seed, art.TargetRule.Index, art.TargetRule.Type, len(art.MinimizedPlan.Faults))
		} else {
			fmt.Fprintf(stdout, "replay failed with different rule(s): seed=%d target=[%d] %s did not reproduce faults=%d\n",
				art.Seed, art.TargetRule.Index, art.TargetRule.Type, len(art.MinimizedPlan.Faults))
		}
		return exitFail
	}

	fmt.Fprintf(stdout, "replay ok: no reliability violation reproduced (seed=%d faults=%d)\n",
		art.Seed, len(art.MinimizedPlan.Faults))
	return exitOK
}

func serveDemoCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve-demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listenAddr := fs.String("listen", "127.0.0.1:8090", "HTTP listen address for demo API")
	buggyConfigPath := fs.String("buggy-config", "", "path to redeliver.yaml for the buggy store preset")
	fixedConfigPath := fs.String("fixed-config", "", "path to redeliver.yaml for the fixed store preset")
	seed := fs.Int64("seed", demo.DefaultSeed, "deterministic RNG seed used for demo runs")
	cooldown := fs.Duration("cooldown", demo.DefaultCooldown, "cooldown between demo runs")

	if err := fs.Parse(args); err != nil {
		return exitSetup
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return exitSetup
	}
	if *buggyConfigPath == "" {
		fmt.Fprintln(stderr, "error: missing required flag --buggy-config <path>")
		return exitSetup
	}
	if *fixedConfigPath == "" {
		fmt.Fprintln(stderr, "error: missing required flag --fixed-config <path>")
		return exitSetup
	}
	if *cooldown <= 0 {
		fmt.Fprintf(stderr, "error: --cooldown must be > 0, got %s\n", *cooldown)
		return exitSetup
	}

	buggyPreset, err := loadPresetConfig(*buggyConfigPath)
	if err != nil {
		fmt.Fprintf(stderr, "buggy preset error: %v\n", err)
		return exitSetup
	}
	fixedPreset, err := loadPresetConfig(*fixedConfigPath)
	if err != nil {
		fmt.Fprintf(stderr, "fixed preset error: %v\n", err)
		return exitSetup
	}
	if buggyTarget, fixedTarget := normalizeTargetURL(buggyPreset.Config.Target), normalizeTargetURL(fixedPreset.Config.Target); buggyTarget == fixedTarget {
		fmt.Fprintf(stderr, "config error: --buggy-config and --fixed-config must use distinct target URLs (both resolve to %q)\n", buggyTarget)
		return exitSetup
	}

	demoSrv, err := demo.NewServer(buggyPreset, fixedPreset)
	if err != nil {
		fmt.Fprintf(stderr, "demo server error: %v\n", err)
		return exitSetup
	}
	demoSrv.Seed = *seed
	demoSrv.Cooldown = *cooldown
	demoSrv.Logf = func(format string, args ...any) {
		fmt.Fprintf(stderr, format+"\n", args...)
	}

	idleSinks := make(map[string]*demo.IdleSink)
	closeIdleSinks := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for _, is := range idleSinks {
			_ = is.Close(closeCtx)
		}
	}
	for _, addr := range []string{buggyPreset.Config.Sink, fixedPreset.Config.Sink} {
		if _, exists := idleSinks[addr]; exists {
			continue
		}
		is := demo.NewIdleSink(addr)
		if err := is.Start(); err != nil {
			closeIdleSinks()
			fmt.Fprintf(stderr, "idle sink error: %v\n", err)
			return exitSetup
		}
		idleSinks[addr] = is
	}
	defer closeIdleSinks()
	demoSrv.IdleSinks = idleSinks

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		fmt.Fprintf(stderr, "listen error: %v\n", err)
		return exitSetup
	}

	httpSrv := &http.Server{
		Handler:           demoSrv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      demo.DefaultRunTimeout + 10*time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	fmt.Fprintf(stdout, "demo server listening on http://%s (seed=%d cooldown=%s)\n", ln.Addr().String(), *seed, *cooldown)

	select {
	case err := <-serveErr:
		if err != nil {
			fmt.Fprintf(stderr, "demo server failed: %v\n", err)
			return exitSetup
		}
		return exitOK
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(stderr, "demo server shutdown error: %v\n", err)
			return exitSetup
		}
		return exitOK
	}
}

func loadPresetConfig(configPath string) (demo.PresetConfig, error) {
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return demo.PresetConfig{}, fmt.Errorf("config error: %w", err)
	}
	events, err := config.LoadEvents(cfg.Events)
	if err != nil {
		return demo.PresetConfig{}, fmt.Errorf("events error: %w", err)
	}
	secret := os.Getenv(cfg.SecretEnv)
	if strings.TrimSpace(secret) == "" {
		return demo.PresetConfig{}, fmt.Errorf("environment variable %q is not set", cfg.SecretEnv)
	}
	return demo.PresetConfig{
		Config: cfg,
		Events: events,
		Secret: secret,
	}, nil
}

func normalizeTargetURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

func printFailures(w io.Writer, seed int64, results []rules.Result) {
	for _, r := range rules.Failed(results) {
		fmt.Fprintf(w, "rule failed (seed=%d rules[%d] %s): %s\n", seed, r.RuleIndex, r.Type, r.Message)
	}
}
