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
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/provider"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

const (
	DefaultSettleQuiet   = 300 * time.Millisecond
	DefaultSettleTimeout = 3 * time.Second
	DefaultHTTPTimeout   = 5 * time.Second
	defaultPollInterval  = 25 * time.Millisecond
	maxBodyBytes         = 1 << 20
)

// Options configures optional runtime parameters for RunClean.
// Zero values select package defaults.
type Options struct {
	HTTPClient          *http.Client
	SettleQuiet         time.Duration
	SettleTimeout       time.Duration
	ProviderMaxAttempts int
	ProviderBaseBackoff time.Duration
	Now                 func() time.Time
	Sleep               func(context.Context, time.Duration) error
}

// Result captures the outputs of a single clean run.
type Result struct {
	EventsSent    int                       `json:"events_sent"`
	Deliveries    []sink.Record             `json:"deliveries"`
	UniqueEffects []sink.Record             `json:"unique_effects"`
	SendResults   []provider.DeliveryResult `json:"send_results"`
	State         json.RawMessage           `json:"state"`
	SinkAddr      string                    `json:"sink_addr"`
}

type fixtureOrder struct {
	ID         string `json:"id"`
	TotalCents int64  `json:"total_cents"`
}

type resetRequest struct {
	Orders []fixtureOrder `json:"orders"`
}

// RunClean starts the effect sink, resets the store with fixture orders derived from events,
// checks store health, sends every event in deterministic order with HMAC signing,
// waits for effects to settle, and fetches final store state.
func RunClean(ctx context.Context, cfg *config.Config, events []config.Event, secret string, opts Options) (*Result, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}
	if len(events) == 0 {
		return nil, errors.New("events list is empty")
	}
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("webhook secret is empty")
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

	client := &provider.Client{
		Target:      cfg.Target,
		Secret:      secret,
		HTTPClient:  httpClient,
		MaxAttempts: opts.ProviderMaxAttempts,
		BaseBackoff: opts.ProviderBaseBackoff,
		Now:         opts.Now,
		Sleep:       opts.Sleep,
	}

	sendResults := make([]provider.DeliveryResult, 0, len(events))
	for i, ev := range events {
		res, err := client.Send(ctx, ev.Raw)
		if err != nil {
			return nil, fmt.Errorf("send event %d (%s): %w", i, ev.ID, err)
		}
		sendResults = append(sendResults, res)
	}

	if err := waitForSettle(ctx, sinkSrv, settleQuiet, settleTimeout); err != nil {
		return nil, err
	}

	stateRaw, err := fetchState(ctx, httpClient, cfg.State)
	if err != nil {
		return nil, err
	}

	return &Result{
		EventsSent:    len(events),
		Deliveries:    sinkSrv.Deliveries(),
		UniqueEffects: sinkSrv.UniqueEffects(),
		SendResults:   sendResults,
		State:         stateRaw,
		SinkAddr:      sinkSrv.Addr(),
	}, nil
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

func waitForSettle(ctx context.Context, s *sink.Server, quiet, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	lastCount := len(s.Deliveries())
	lastChange := time.Now()

	ticker := time.NewTicker(defaultPollInterval)
	defer ticker.Stop()

	for {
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
