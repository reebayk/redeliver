package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/runner"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

func TestIdleSinkRequests(t *testing.T) {
	is := NewIdleSink("127.0.0.1:0")
	h := is.Handler()

	tests := []struct {
		name       string
		method     string
		path       string
		key        string
		body       string
		wantStatus int
		wantIdle   bool
	}{
		{name: "shipment without key (buggy)", method: http.MethodPost, path: "/effects/shipment", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusOK, wantIdle: true},
		{name: "receipt with key (fixed)", method: http.MethodPost, path: "/effects/receipt_email", key: "ord_1:receipt_email", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusOK, wantIdle: true},
		{name: "wrong method", method: http.MethodGet, path: "/effects/shipment", body: "", wantStatus: http.StatusMethodNotAllowed},
		{name: "unknown effect", method: http.MethodPost, path: "/effects/sms", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusNotFound},
		{name: "invalid json", method: http.MethodPost, path: "/effects/shipment", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing order_id", method: http.MethodPost, path: "/effects/shipment", body: `{}`, wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantIdle {
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if body["ok"] != true || body["idle"] != true {
					t.Fatalf("body = %+v, want ok=true idle=true", body)
				}
			}
		})
	}
}

func TestIdleSinkHandoffAndRestore(t *testing.T) {
	is := NewIdleSink("127.0.0.1:0")
	if err := is.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = is.Close(ctx)
	}()

	addr := is.Addr()
	// Pin addr so restoring rebinds the exact same port that was handed off.
	is.addr = addr

	postEffect := func() (map[string]any, int) {
		t.Helper()
		// Disable keep-alives so successive calls hit the currently bound server rather than
		// reusing a pooled socket from the server that just relinquished the port.
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Post("http://"+addr+"/effects/shipment", "application/json", bytes.NewBufferString(`{"order_id":"ord_1"}`))
		if err != nil {
			t.Fatalf("post effect: %v", err)
		}
		defer resp.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return body, resp.StatusCode
	}

	// Before pause, idle sink responds with idle=true.
	body, code := postEffect()
	if code != http.StatusOK || body["idle"] != true {
		t.Fatalf("before pause: code=%d body=%+v, want 200 idle=true", code, body)
	}

	// During pause, a real sink.Server can bind the exact same address.
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runErr, restoreErr := is.WithPaused(stopCtx, func() error {
		if is.IsListening() {
			t.Fatal("expected idle sink not to be listening during handoff")
		}
		realSink := sink.NewServer()
		realSink.AllowMissingKey = true
		if err := realSink.Start(addr); err != nil {
			return err
		}
		defer func() {
			c, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			_ = realSink.Close(c)
		}()

		body, code := postEffect()
		if code != http.StatusOK || body["idle"] != nil {
			t.Fatalf("during handoff: code=%d body=%+v, want real sink response without idle flag", code, body)
		}
		if len(realSink.Deliveries()) != 1 {
			t.Fatalf("real sink deliveries = %d, want 1", len(realSink.Deliveries()))
		}
		return nil
	})
	if runErr != nil || restoreErr != nil {
		t.Fatalf("WithPaused: runErr=%v restoreErr=%v", runErr, restoreErr)
	}

	// After handoff, idle sink is restored and responds with idle=true again.
	if !is.IsListening() {
		t.Fatal("expected idle sink to be restored after handoff")
	}
	body, code = postEffect()
	if code != http.StatusOK || body["idle"] != true {
		t.Fatalf("after restore: code=%d body=%+v, want 200 idle=true", code, body)
	}

	// Even if fn returns an error, idle sink must be restored.
	sentinel := errors.New("experiment boom")
	runErr, restoreErr = is.WithPaused(stopCtx, func() error { return sentinel })
	if !errors.Is(runErr, sentinel) || restoreErr != nil {
		t.Fatalf("WithPaused error path: runErr=%v restoreErr=%v", runErr, restoreErr)
	}
	if !is.IsListening() {
		t.Fatal("expected idle sink to be restored after failed experiment")
	}
}

func TestIdleSinkCloseDuringPausePreventsRestart(t *testing.T) {
	is := NewIdleSink("127.0.0.1:0")
	if err := is.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	is.addr = is.Addr()

	entered := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = is.WithPaused(ctx, func() error {
			close(entered)
			<-release
			return nil
		})
	}()

	<-entered
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := is.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(release)
	wg.Wait()

	if is.IsListening() {
		t.Fatal("idle sink restarted after Close was called")
	}
	if err := is.Start(); err == nil {
		t.Fatal("expected Start after Close to return an error")
	}
}

func TestServerPausesAndRestoresIdleSinkWithoutFabricatingDeliveries(t *testing.T) {
	is := NewIdleSink("127.0.0.1:0")
	if err := is.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = is.Close(ctx)
	}()
	addr := is.Addr()
	is.addr = addr

	// Send an idle storefront notification before running any experiment.
	resp, err := http.Post("http://"+addr+"/effects/shipment", "application/json", bytes.NewBufferString(`{"order_id":"ord_storefront"}`))
	if err != nil {
		t.Fatalf("idle storefront effect: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("idle effect status = %d, want 200", resp.StatusCode)
	}

	buggy := testPresetConfig("http://buggy.local")
	buggy.Config.Sink = addr
	fixed := testPresetConfig("http://fixed.local")
	fixed.Config.Sink = addr

	srv, err := NewServer(buggy, fixed)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.IdleSinks = map[string]*IdleSink{addr: is}
	srv.Logf = t.Logf
	srv.RunFunc = func(_ context.Context, cfg *config.Config, _ []config.Event, _ string, p *plan.Plan, _ runner.Options) (*runner.Result, error) {
		realSink := sink.NewServer()
		if err := realSink.Start(cfg.Sink); err != nil {
			return nil, err
		}
		defer func() {
			c, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			_ = realSink.Close(c)
		}()
		return &runner.Result{
			Plan:          p,
			EventsSent:    len(p.Schedule),
			Deliveries:    realSink.Deliveries(),
			UniqueEffects: realSink.UniqueEffects(),
			Passed:        true,
		}, nil
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"fixed"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /demo/run status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	var runResp RunResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &runResp); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	if runResp.Summary.TotalDeliveries != 0 || runResp.Summary.UniqueEffects != 0 {
		t.Fatalf("idle effect leaked into experiment summary: %+v", runResp.Summary)
	}
	if !is.IsListening() {
		t.Fatal("expected idle sink to be restored after POST /demo/run")
	}
}
