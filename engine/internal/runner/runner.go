package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/provider"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

const (
	DefaultSettleQuiet   = 300 * time.Millisecond
	DefaultSettleTimeout = 3 * time.Second
	DefaultHTTPTimeout   = 5 * time.Second
	defaultPollInterval  = 25 * time.Millisecond
	maxBodyBytes         = 1 << 20
)

// CrashOptions configures a single deterministic crash-and-restart boundary for a run.
type CrashOptions struct {
	Spec       crash.Spec
	Controller crash.Controller
}

// Options configures optional runtime parameters for RunClean and RunPlan.
// Zero values select package defaults.
type Options struct {
	HTTPClient          *http.Client
	SettleQuiet         time.Duration
	SettleTimeout       time.Duration
	ProviderMaxAttempts int
	ProviderBaseBackoff time.Duration
	Crash               *CrashOptions
	Now                 func() time.Time
	Sleep               func(context.Context, time.Duration) error
}

// Result captures the outputs of a single engine run.
type Result struct {
	Plan           *plan.Plan                `json:"plan,omitempty"`
	EventsSent     int                       `json:"events_sent"`
	Deliveries     []sink.Record             `json:"deliveries"`
	UniqueEffects  []sink.Record             `json:"unique_effects"`
	SendResults    []provider.DeliveryResult `json:"send_results"`
	State          json.RawMessage           `json:"state"`
	RuleResults    []rules.Result            `json:"rule_results,omitempty"`
	Passed         bool                      `json:"passed"`
	CrashTriggered bool                      `json:"crash_triggered,omitempty"`
	Restarted      bool                      `json:"restarted,omitempty"`
	SinkAddr       string                    `json:"sink_addr"`
}

type fixtureOrder struct {
	ID         string `json:"id"`
	TotalCents int64  `json:"total_cents"`
}

type resetRequest struct {
	Orders []fixtureOrder `json:"orders"`
}

// RunClean runs a zero-fault in-order delivery plan and evaluates configured rules (when present).
func RunClean(ctx context.Context, cfg *config.Config, events []config.Event, secret string, opts Options) (*Result, error) {
	p, err := plan.Generate(events, plan.CleanProfile(), 0)
	if err != nil {
		return nil, fmt.Errorf("generate clean plan: %w", err)
	}
	return runPlan(ctx, cfg, events, secret, p, opts, false)
}

// RunPlan starts the effect sink, resets the store with fixture orders derived from events,
// resets the sink to discard any stale effects, checks store health, executes the fault plan,
// waits for effects to settle, fetches final store state, and evaluates configured rules.
// Direct RunPlan calls require at least one configured rule in cfg.Rules.
func RunPlan(ctx context.Context, cfg *config.Config, events []config.Event, secret string, p *plan.Plan, opts Options) (*Result, error) {
	return runPlan(ctx, cfg, events, secret, p, opts, true)
}

func runPlan(ctx context.Context, cfg *config.Config, events []config.Event, secret string, p *plan.Plan, opts Options, requireRules bool) (*Result, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}
	if len(events) == 0 {
		return nil, errors.New("events list is empty")
	}
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("webhook secret is empty")
	}
	if requireRules && len(cfg.Rules) == 0 {
		return nil, errors.New("config rules list is empty")
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("invalid plan: %w", err)
	}
	if opts.ProviderMaxAttempts > 0 && opts.ProviderMaxAttempts < p.MaxAttempts {
		return nil, fmt.Errorf("provider max attempts (%d) must be >= plan max_attempts (%d)", opts.ProviderMaxAttempts, p.MaxAttempts)
	}
	if opts.Crash != nil {
		if err := opts.Crash.Spec.Validate(); err != nil {
			return nil, fmt.Errorf("invalid crash spec: %w", err)
		}
		if opts.Crash.Controller == nil {
			return nil, errors.New("crash controller is nil")
		}
	}

	rawByID := make(map[string]json.RawMessage, len(events))
	for _, ev := range events {
		rawByID[ev.ID] = ev.Raw
	}
	for _, id := range p.Events {
		if _, ok := rawByID[id]; !ok {
			return nil, fmt.Errorf("plan references event %q missing from events file", id)
		}
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	settleQuiet := opts.SettleQuiet
	if settleQuiet <= 0 {
		settleQuiet = DefaultSettleQuiet
	}
	settleTimeout := opts.SettleTimeout
	if settleTimeout <= 0 {
		settleTimeout = DefaultSettleTimeout
	}

	sinkSrv := sink.NewServer()
	// Allow keyless effects so deliberately buggy apps (which omit Idempotency-Key)
	// are recorded without deduplication instead of failing with HTTP 400.
	sinkSrv.AllowMissingKey = true
	if err := sinkSrv.Start(cfg.Sink); err != nil {
		return nil, fmt.Errorf("start sink: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sinkSrv.Close(shutdownCtx)
	}()

	if err := resetStore(ctx, httpClient, cfg.Reset, buildFixtureOrders(events)); err != nil {
		return nil, err
	}
	// Clear any stale effects delivered by a previous run's in-flight worker before reset completed.
	sinkSrv.Reset()
	if err := checkHealth(ctx, httpClient, cfg.Health); err != nil {
		return nil, err
	}

	var crashCoord *crashCoordinator
	if opts.Crash != nil {
		crashCoord = &crashCoordinator{
			sinkSrv:    sinkSrv,
			ctrl:       opts.Crash.Controller,
			httpClient: httpClient,
			healthURL:  cfg.Health,
		}
		spec := opts.Crash.Spec
		if err := sinkSrv.ArmCrash(spec.Effect, spec.OrderID, spec.When, func() error {
			return opts.Crash.Controller.Kill(ctx)
		}); err != nil {
			return nil, fmt.Errorf("arm crash: %w", err)
		}
	}

	maxAttempts := opts.ProviderMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = p.MaxAttempts
	}
	baseBackoff := opts.ProviderBaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = provider.DefaultBaseBackoff
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}

	singleClient := &provider.Client{
		Target:      cfg.Target,
		Secret:      secret,
		HTTPClient:  httpClient,
		MaxAttempts: 1,
		BaseBackoff: baseBackoff,
		Now:         nowFn,
		Sleep:       sleepFn,
	}

	sendResults, err := executeSchedule(ctx, p.Schedule, rawByID, singleClient, maxAttempts, baseBackoff, nowFn, sleepFn, crashCoord)
	if err != nil {
		return nil, err
	}

	if err := waitForSettle(ctx, sinkSrv, settleQuiet, settleTimeout, crashCoord); err != nil {
		return nil, err
	}

	var crashTriggered, restarted bool
	if crashCoord != nil {
		fired, crashErr := sinkSrv.CrashStatus()
		if crashErr != nil {
			return nil, fmt.Errorf("crash kill failed: %w", crashErr)
		}
		if !fired {
			return nil, fmt.Errorf("armed crash did not trigger (%s %s %s)", opts.Crash.Spec.Effect, opts.Crash.Spec.OrderID, opts.Crash.Spec.When)
		}
		crashTriggered = true
		didRestart, rErr := crashCoord.ensureRestarted(ctx)
		if rErr != nil {
			return nil, rErr
		}
		if !didRestart {
			return nil, errors.New("service was not restarted after crash")
		}
		restarted = true
	}

	stateRaw, err := fetchState(ctx, httpClient, cfg.State)
	if err != nil {
		return nil, err
	}

	deliveries := sinkSrv.Deliveries()
	uniqueEffects := sinkSrv.UniqueEffects()

	var ruleResults []rules.Result
	passed := true
	if len(cfg.Rules) > 0 {
		ruleResults, err = rules.Evaluate(cfg.Rules, uniqueEffects, stateRaw)
		if err != nil {
			return nil, fmt.Errorf("evaluate rules: %w", err)
		}
		passed = rules.AllPassed(ruleResults)
	}

	return &Result{
		Plan:           p,
		EventsSent:     len(sendResults),
		Deliveries:     deliveries,
		UniqueEffects:  uniqueEffects,
		SendResults:    sendResults,
		State:          stateRaw,
		RuleResults:    ruleResults,
		Passed:         passed,
		CrashTriggered: crashTriggered,
		Restarted:      restarted,
		SinkAddr:       sinkSrv.Addr(),
	}, nil
}

type crashCoordinator struct {
	mu         sync.Mutex
	sinkSrv    *sink.Server
	ctrl       crash.Controller
	httpClient *http.Client
	healthURL  string
	restarted  bool
}

func (c *crashCoordinator) ensureRestarted(ctx context.Context) (bool, error) {
	if c == nil {
		return false, nil
	}
	fired, crashErr := c.sinkSrv.WaitCrashDone(ctx)
	if crashErr != nil {
		return false, fmt.Errorf("crash kill failed: %w", crashErr)
	}
	if !fired {
		return false, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restarted {
		return true, nil
	}
	if err := c.ctrl.Start(ctx); err != nil {
		return false, fmt.Errorf("restart service after crash: %w", err)
	}
	if err := waitForHealth(ctx, c.httpClient, c.healthURL, 15*time.Second); err != nil {
		return false, fmt.Errorf("service did not become healthy after restart: %w", err)
	}
	c.restarted = true
	return true, nil
}

func waitForHealth(ctx context.Context, client *http.Client, healthURL string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := checkHealth(ctx, client, healthURL); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %q: %w", healthURL, lastErr)
		}
		if err := sleepWithContext(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func executeSchedule(
	ctx context.Context,
	schedule []plan.DeliveryStep,
	rawByID map[string]json.RawMessage,
	singleClient *provider.Client,
	maxAttempts int,
	baseBackoff time.Duration,
	nowFn func() time.Time,
	sleepFn func(context.Context, time.Duration) error,
	crashCoord *crashCoordinator,
) ([]provider.DeliveryResult, error) {
	results := make([]provider.DeliveryResult, len(schedule))
	dispatched := make([]bool, len(schedule))

	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  []error
	)
	recordErr := func(err error) {
		errMu.Lock()
		errs = append(errs, err)
		errMu.Unlock()
	}

	for i, step := range schedule {
		if dispatched[i] {
			continue
		}

		// Concurrent group: release all matching slots simultaneously behind a barrier.
		if step.ConcurrentGroup != "" {
			indices := make([]int, 0, 2)
			delayMS := 0
			for j := i; j < len(schedule); j++ {
				if schedule[j].ConcurrentGroup == step.ConcurrentGroup {
					dispatched[j] = true
					indices = append(indices, j)
					if schedule[j].DelayMS > delayMS {
						delayMS = schedule[j].DelayMS
					}
				}
			}

			launchGroup := func() {
				if delayMS > 0 {
					if err := sleepFn(ctx, time.Duration(delayMS)*time.Millisecond); err != nil {
						recordErr(fmt.Errorf("delay concurrent group %s: %w", step.ConcurrentGroup, err))
						return
					}
				}
				start := make(chan struct{})
				var groupWG sync.WaitGroup
				for _, idx := range indices {
					s := schedule[idx]
					groupWG.Add(1)
					go func(slot int, st plan.DeliveryStep) {
						defer groupWG.Done()
						<-start
						res, err := sendWithFaults(ctx, singleClient, rawByID[st.EventID], st.Drops, maxAttempts, baseBackoff, nowFn, sleepFn, crashCoord)
						results[slot] = res
						if err != nil {
							recordErr(fmt.Errorf("send event %d (%s): %w", slot, st.EventID, err))
						}
					}(idx, s)
				}
				close(start)
				groupWG.Wait()
			}

			if delayMS > 0 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					launchGroup()
				}()
			} else {
				launchGroup()
			}
			continue
		}

		dispatched[i] = true
		if step.DelayMS > 0 {
			wg.Add(1)
			go func(slot int, st plan.DeliveryStep) {
				defer wg.Done()
				if err := sleepFn(ctx, time.Duration(st.DelayMS)*time.Millisecond); err != nil {
					recordErr(fmt.Errorf("delay event %d (%s): %w", slot, st.EventID, err))
					return
				}
				res, err := sendWithFaults(ctx, singleClient, rawByID[st.EventID], st.Drops, maxAttempts, baseBackoff, nowFn, sleepFn, crashCoord)
				results[slot] = res
				if err != nil {
					recordErr(fmt.Errorf("send event %d (%s): %w", slot, st.EventID, err))
				}
			}(i, step)
			continue
		}

		res, err := sendWithFaults(ctx, singleClient, rawByID[step.EventID], step.Drops, maxAttempts, baseBackoff, nowFn, sleepFn, crashCoord)
		results[i] = res
		if err != nil {
			wg.Wait()
			return results, fmt.Errorf("send event %d (%s): %w", i, step.EventID, err)
		}
	}

	wg.Wait()
	if len(errs) > 0 {
		return results, errs[0]
	}
	return results, nil
}

func sendWithFaults(
	ctx context.Context,
	singleClient *provider.Client,
	rawBody []byte,
	drops []plan.DropAction,
	maxAttempts int,
	baseBackoff time.Duration,
	nowFn func() time.Time,
	sleepFn func(context.Context, time.Duration) error,
	crashCoord *crashCoordinator,
) (provider.DeliveryResult, error) {
	dropByAttempt := make(map[int]string, len(drops))
	for _, d := range drops {
		dropByAttempt[d.Attempt] = d.Type
	}

	var result provider.DeliveryResult
	var lastErr error

	for attemptNum := 1; attemptNum <= maxAttempts; attemptNum++ {
		if dropType, hasDrop := dropByAttempt[attemptNum]; hasDrop {
			switch dropType {
			case plan.FaultDropRequest:
				result.Attempts = append(result.Attempts, provider.Attempt{
					Number: attemptNum,
					SentAt: nowFn().UTC(),
					Err:    "injected drop_request",
				})
				lastErr = fmt.Errorf("webhook attempt %d dropped before send (drop_request)", attemptNum)
			case plan.FaultDropResponse:
				attemptStart := nowFn().UTC()
				res, err := singleClient.Send(ctx, rawBody)
				if len(res.Attempts) > 0 {
					rec := res.Attempts[0]
					rec.Number = attemptNum
					if rec.Err != "" {
						rec.Err = "injected drop_response: " + rec.Err
					} else if err != nil {
						rec.Err = "injected drop_response: " + err.Error()
					} else {
						rec.Err = "injected drop_response"
					}
					result.Attempts = append(result.Attempts, rec)
				} else {
					errMsg := "injected drop_response"
					if err != nil {
						errMsg = "injected drop_response: " + err.Error()
					}
					result.Attempts = append(result.Attempts, provider.Attempt{
						Number: attemptNum,
						SentAt: attemptStart,
						Err:    errMsg,
					})
				}
				if err != nil {
					lastErr = fmt.Errorf("webhook attempt %d (drop_response) failed: %w", attemptNum, err)
					if crashCoord != nil {
						if _, rErr := crashCoord.ensureRestarted(ctx); rErr != nil {
							return result, rErr
						}
					}
				} else {
					lastErr = fmt.Errorf("webhook attempt %d response dropped (drop_response)", attemptNum)
				}
			}

			if attemptNum < maxAttempts {
				delay := baseBackoff << (attemptNum - 1)
				if err := sleepFn(ctx, delay); err != nil {
					return result, fmt.Errorf("webhook retry backoff interrupted after attempt %d: %w", attemptNum, err)
				}
			}
			continue
		}

		res, err := singleClient.Send(ctx, rawBody)
		if len(res.Attempts) > 0 {
			rec := res.Attempts[0]
			rec.Number = attemptNum
			result.Attempts = append(result.Attempts, rec)
			result.StatusCode = rec.StatusCode
		}
		if err == nil {
			return result, nil
		}
		lastErr = err
		// If a crash was triggered mid-request (e.g. buggy handler killed while waiting on sink),
		// restart and wait for /health before retrying.
		if crashCoord != nil {
			if _, rErr := crashCoord.ensureRestarted(ctx); rErr != nil {
				return result, rErr
			}
		}
		// Non-429 4xx responses are not retryable.
		if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests {
			return result, lastErr
		}
		if attemptNum < maxAttempts {
			delay := baseBackoff << (attemptNum - 1)
			if err := sleepFn(ctx, delay); err != nil {
				return result, fmt.Errorf("webhook retry backoff interrupted after attempt %d: %w", attemptNum, err)
			}
		}
	}

	return result, fmt.Errorf("webhook delivery failed after %d attempts: %w", maxAttempts, lastErr)
}

func buildFixtureOrders(events []config.Event) []fixtureOrder {
	seen := make(map[string]struct{}, len(events))
	orders := make([]fixtureOrder, 0, len(events))
	for _, ev := range events {
		if _, ok := seen[ev.Data.OrderID]; ok {
			continue
		}
		seen[ev.Data.OrderID] = struct{}{}
		orders = append(orders, fixtureOrder{
			ID:         ev.Data.OrderID,
			TotalCents: ev.Data.AmountCents,
		})
	}
	return orders
}

func resetStore(ctx context.Context, client *http.Client, resetURL string, orders []fixtureOrder) error {
	payload, err := json.Marshal(resetRequest{Orders: orders})
	if err != nil {
		return fmt.Errorf("marshal reset payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resetURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build reset request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("reset store %q: %w", resetURL, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("reset store %q returned HTTP %d", resetURL, resp.StatusCode)
	}
	return nil
}

func checkHealth(ctx context.Context, client *http.Client, healthURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return fmt.Errorf("build health request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("check health %q: %w", healthURL, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("check health %q returned HTTP %d", healthURL, resp.StatusCode)
	}
	return nil
}

func fetchState(ctx context.Context, client *http.Client, stateURL string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, stateURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build state request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch state %q: %w", stateURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read state %q: %w", stateURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch state %q returned HTTP %d", stateURL, resp.StatusCode)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("fetch state %q returned invalid JSON", stateURL)
	}
	return json.RawMessage(bytes.TrimSpace(body)), nil
}

func waitForSettle(ctx context.Context, s *sink.Server, quiet, timeout time.Duration, crashCoord *crashCoordinator) error {
	deadline := time.Now().Add(timeout)
	lastCount := len(s.Deliveries())
	lastChange := time.Now()
	restartedSeen := false

	ticker := time.NewTicker(defaultPollInterval)
	defer ticker.Stop()

	for {
		if crashCoord != nil && !restartedSeen {
			didRestart, err := crashCoord.ensureRestarted(ctx)
			if err != nil {
				return err
			}
			if didRestart {
				restartedSeen = true
				lastChange = time.Now()
				deadline = time.Now().Add(timeout)
			}
		}
		if time.Since(lastChange) >= quiet || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("settle wait cancelled: %w", ctx.Err())
		case <-ticker.C:
			if count := len(s.Deliveries()); count != lastCount {
				lastCount = count
				lastChange = time.Now()
			}
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
