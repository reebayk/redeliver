package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/provider"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/runner"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

func testPresetConfig(target string) PresetConfig {
	return PresetConfig{
		Config: &config.Config{
			Target:       target,
			SecretEnv:    "WEBHOOK_SECRET",
			Reset:        target + "/reset",
			State:        target + "/state",
			Health:       target + "/health",
			Sink:         "127.0.0.1:0",
			CrashService: "store",
			Rules: []config.Rule{
				{Type: config.RuleAtMostOnce, Effect: sink.EffectShipment, Key: "order_id"},
			},
		},
		Events: []config.Event{
			{
				ID:   "evt_1",
				Type: config.EventPaymentSucceeded,
				Data: config.EventData{OrderID: "ord_1", AmountCents: 1200},
				Raw:  json.RawMessage(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`),
			},
			{
				ID:   "evt_2",
				Type: config.EventPaymentSucceeded,
				Data: config.EventData{OrderID: "ord_2", AmountCents: 1800},
				Raw:  json.RawMessage(`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":1800}}`),
			},
		},
		Secret: "test-secret",
	}
}

func newTestServer(t *testing.T, fn RunFunc) *Server {
	t.Helper()
	srv, err := NewServer(testPresetConfig("http://buggy.local"), testPresetConfig("http://fixed.local"))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.Seed = 1
	srv.Cooldown = 2 * time.Second
	if fn != nil {
		srv.RunFunc = fn
	}
	return srv
}

func TestHealthEndpoint(t *testing.T) {
	srv := newTestServer(t, nil)
	h := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/demo/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /demo/health status = %d, want %d", rec.Code, http.StatusOK)
	}
	var body map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health body: %v", err)
	}
	if !body["ok"] {
		t.Fatalf("health ok = false, want true")
	}

	postReq := httptest.NewRequest(http.MethodPost, "/demo/health", nil)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /demo/health status = %d, want %d", postRec.Code, http.StatusMethodNotAllowed)
	}
	if got := postRec.Header().Get("Allow"); got != http.MethodGet {
		t.Fatalf("POST /demo/health Allow = %q, want %q", got, http.MethodGet)
	}
}

func TestRunRequestValidation(t *testing.T) {
	called := false
	srv := newTestServer(t, func(context.Context, *config.Config, []config.Event, string, *plan.Plan, runner.Options) (*runner.Result, error) {
		called = true
		return &runner.Result{Passed: true}, nil
	})
	h := srv.Handler()

	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{name: "wrong method GET", method: http.MethodGet, path: "/demo/run", wantStatus: http.StatusMethodNotAllowed},
		{name: "query param rejected", method: http.MethodPost, path: "/demo/run?url=http://evil", body: `{"preset":"buggy"}`, wantStatus: http.StatusBadRequest},
		{name: "empty body", method: http.MethodPost, path: "/demo/run", body: "", wantStatus: http.StatusBadRequest},
		{name: "malformed json", method: http.MethodPost, path: "/demo/run", body: `{"preset":`, wantStatus: http.StatusBadRequest},
		{name: "json null", method: http.MethodPost, path: "/demo/run", body: `null`, wantStatus: http.StatusBadRequest},
		{name: "unknown field url", method: http.MethodPost, path: "/demo/run", body: `{"preset":"buggy","url":"http://evil"}`, wantStatus: http.StatusBadRequest},
		{name: "unknown field seed", method: http.MethodPost, path: "/demo/run", body: `{"preset":"fixed","seed":99}`, wantStatus: http.StatusBadRequest},
		{name: "trailing json object", method: http.MethodPost, path: "/demo/run", body: `{"preset":"buggy"}{}`, wantStatus: http.StatusBadRequest},
		{name: "missing preset", method: http.MethodPost, path: "/demo/run", body: `{}`, wantStatus: http.StatusBadRequest},
		{name: "empty preset", method: http.MethodPost, path: "/demo/run", body: `{"preset":""}`, wantStatus: http.StatusBadRequest},
		{name: "uppercase preset", method: http.MethodPost, path: "/demo/run", body: `{"preset":"BUGGY"}`, wantStatus: http.StatusBadRequest},
		{name: "invalid preset", method: http.MethodPost, path: "/demo/run", body: `{"preset":"admin"}`, wantStatus: http.StatusBadRequest},
		{name: "oversized body", method: http.MethodPost, path: "/demo/run", body: `{"preset":"` + strings.Repeat("a", maxRequestBytes) + `"}`, wantStatus: http.StatusRequestEntityTooLarge},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if called {
				t.Fatal("RunFunc should not be called for invalid request")
			}
		})
	}
}

func TestPresetRoutingIsolation(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var seenTargets []string
	srv := newTestServer(t, func(_ context.Context, cfg *config.Config, _ []config.Event, _ string, p *plan.Plan, _ runner.Options) (*runner.Result, error) {
		seenTargets = append(seenTargets, cfg.Target)
		return &runner.Result{Plan: p, Passed: true}, nil
	})
	srv.Now = func() time.Time { return now }
	h := srv.Handler()

	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"buggy"}`)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("buggy status = %d, want 200", rec1.Code)
	}

	now = now.Add(3 * time.Second)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"fixed"}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("fixed status = %d, want 200", rec2.Code)
	}

	if len(seenTargets) != 2 || seenTargets[0] != "http://buggy.local" || seenTargets[1] != "http://fixed.local" {
		t.Fatalf("targets = %v, want [http://buggy.local http://fixed.local]", seenTargets)
	}
}

func TestSingleJobConcurrencyAndCooldown(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	started := make(chan struct{})
	release := make(chan struct{})

	srv := newTestServer(t, func(_ context.Context, _ *config.Config, _ []config.Event, _ string, p *plan.Plan, _ runner.Options) (*runner.Result, error) {
		close(started)
		<-release
		return &runner.Result{Plan: p, Passed: true}, nil
	})
	srv.Now = func() time.Time { return now }
	srv.Cooldown = 5 * time.Second
	h := srv.Handler()

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"fixed"}`)))
		firstDone <- rec
	}()

	<-started

	// Concurrent second request must get 429 immediately.
	concurrentRec := httptest.NewRecorder()
	h.ServeHTTP(concurrentRec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"buggy"}`)))
	if concurrentRec.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent request status = %d, want %d", concurrentRec.Code, http.StatusTooManyRequests)
	}
	if concurrentRec.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}

	close(release)
	firstRec := <-firstDone
	if firstRec.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", firstRec.Code)
	}

	// During cooldown window, next request must get 429.
	now = now.Add(2 * time.Second)
	srv.RunFunc = func(_ context.Context, _ *config.Config, _ []config.Event, _ string, p *plan.Plan, _ runner.Options) (*runner.Result, error) {
		return &runner.Result{Plan: p, Passed: true}, nil
	}
	cooldownRec := httptest.NewRecorder()
	h.ServeHTTP(cooldownRec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"fixed"}`)))
	if cooldownRec.Code != http.StatusTooManyRequests {
		t.Fatalf("cooldown request status = %d, want %d", cooldownRec.Code, http.StatusTooManyRequests)
	}

	// Once cooldown elapses, next request succeeds.
	now = now.Add(4 * time.Second)
	afterRec := httptest.NewRecorder()
	h.ServeHTTP(afterRec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"fixed"}`)))
	if afterRec.Code != http.StatusOK {
		t.Fatalf("post-cooldown request status = %d, want 200 (body: %s)", afterRec.Code, afterRec.Body.String())
	}
}

func TestRunnerErrorReturns500WithoutLeakingDetails(t *testing.T) {
	srv := newTestServer(t, func(context.Context, *config.Config, []config.Event, string, *plan.Plan, runner.Options) (*runner.Result, error) {
		return nil, errors.New("secret-value-leaked-in-internal-err")
	})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/demo/run", bytes.NewBufferString(`{"preset":"buggy"}`)))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-value-leaked") {
		t.Fatalf("response leaked internal error details: %s", rec.Body.String())
	}
}

func TestTimelineAndSummaryDerivedFromResult(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	t0Unix := strconv.FormatInt(t0.Unix(), 10)
	t1Unix := strconv.FormatInt(t0.Add(1*time.Second).Unix(), 10)

	p := &plan.Plan{
		Seed: 7,
		Faults: []plan.Fault{
			{ID: "flt_1", Type: plan.FaultDuplicate, EventID: "evt_1", Copies: 1},
		},
		Schedule: []plan.DeliveryStep{
			{Order: 1, EventID: "evt_1", CopyIndex: 0},
			{Order: 2, EventID: "evt_1", CopyIndex: 1},
		},
	}

	ship1 := sink.Record{
		Effect:         sink.EffectShipment,
		OrderID:        "ord_1",
		IdempotencyKey: "",
		ReceivedAt:     t0.Add(100 * time.Millisecond),
		Deduplicated:   false,
	}
	ship2 := sink.Record{
		Effect:         sink.EffectShipment,
		OrderID:        "ord_1",
		IdempotencyKey: "",
		ReceivedAt:     t0.Add(1100 * time.Millisecond),
		Deduplicated:   false,
	}
	receiptDup := sink.Record{
		Effect:         sink.EffectReceiptEmail,
		OrderID:        "ord_1",
		IdempotencyKey: "ord_1:receipt_email",
		ReceivedAt:     t0.Add(1200 * time.Millisecond),
		Deduplicated:   true,
	}
	receiptUnique := sink.Record{
		Effect:         sink.EffectReceiptEmail,
		OrderID:        "ord_1",
		IdempotencyKey: "ord_1:receipt_email",
		ReceivedAt:     t0.Add(200 * time.Millisecond),
		Deduplicated:   false,
	}

	res := &runner.Result{
		Plan:          p,
		EventsSent:    2,
		Deliveries:    []sink.Record{ship2, ship1, receiptDup, receiptUnique},
		UniqueEffects: []sink.Record{ship1, ship2, receiptUnique},
		SendResults: []provider.DeliveryResult{
			{
				Attempts: []provider.Attempt{
					{Number: 1, Err: "injected drop_request"},
					{Number: 2, Timestamp: t0Unix, StatusCode: 200, Duration: 12 * time.Millisecond},
				},
			},
			{
				Attempts: []provider.Attempt{
					{Number: 1, Timestamp: t1Unix, StatusCode: 200, Duration: 8 * time.Millisecond},
				},
			},
		},
		State: json.RawMessage(`{"orders":{"ord_1":{"status":"paid"}}}`),
		RuleResults: []rules.Result{
			{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: false, Message: "effect \"shipment\" occurred 2 times for order \"ord_1\""},
		},
		Passed: false,
	}

	resp := BuildRunResponse(PresetBuggy, p.Seed, res, t0, t0.Add(2*time.Second))

	if resp.Passed {
		t.Fatal("Passed = true, want false")
	}
	if resp.Summary.EventsSent != 2 ||
		resp.Summary.TotalDeliveries != 4 ||
		resp.Summary.UniqueEffects != 3 ||
		resp.Summary.DuplicateDeliveries != 1 ||
		resp.Summary.ShipmentCount != 2 ||
		resp.Summary.ReceiptCount != 1 ||
		resp.Summary.DuplicateShipments != 1 ||
		resp.Summary.FailedRules != 1 {
		t.Fatalf("unexpected summary: %+v", resp.Summary)
	}

	if len(resp.Timeline) != 8 {
		t.Fatalf("timeline len = %d, want 8", len(resp.Timeline))
	}

	// Unsent injected drop_request must preserve empty timestamp and its exact error message.
	if resp.Timeline[0].Kind != "webhook_attempt" || resp.Timeline[0].Timestamp != "" || resp.Timeline[0].Message != "injected drop_request" {
		t.Fatalf("timeline[0] = %+v, want unsent drop_request with empty timestamp", resp.Timeline[0])
	}
	// First sent webhook must precede the first shipment effect at +100ms.
	if resp.Timeline[1].Kind != "webhook_attempt" || resp.Timeline[1].EventID != "evt_1" || resp.Timeline[1].StatusCode != 200 {
		t.Fatalf("timeline[1] = %+v", resp.Timeline[1])
	}
	if resp.Timeline[2].Kind != "effect_delivery" || resp.Timeline[2].Effect != sink.EffectShipment || resp.Timeline[2].Deduplicated == nil || *resp.Timeline[2].Deduplicated {
		t.Fatalf("timeline[2] = %+v", resp.Timeline[2])
	}
	if resp.Timeline[3].Kind != "effect_delivery" || resp.Timeline[3].Effect != sink.EffectReceiptEmail {
		t.Fatalf("timeline[3] = %+v", resp.Timeline[3])
	}
	// Second webhook copy at +1s precedes +1.1s shipment and +1.2s deduplicated receipt.
	if resp.Timeline[4].Kind != "webhook_attempt" || resp.Timeline[4].CopyIndex != 1 {
		t.Fatalf("timeline[4] = %+v", resp.Timeline[4])
	}
	if resp.Timeline[5].Kind != "effect_delivery" || resp.Timeline[5].Effect != sink.EffectShipment {
		t.Fatalf("timeline[5] = %+v", resp.Timeline[5])
	}
	if resp.Timeline[6].Kind != "effect_delivery" || resp.Timeline[6].Deduplicated == nil || !*resp.Timeline[6].Deduplicated {
		t.Fatalf("timeline[6] = %+v, want deduplicated receipt", resp.Timeline[6])
	}
	// Rule evaluation result is last.
	if resp.Timeline[7].Kind != "rule_result" || resp.Timeline[7].RuleIndex == nil || *resp.Timeline[7].RuleIndex != 0 || resp.Timeline[7].Passed == nil || *resp.Timeline[7].Passed {
		t.Fatalf("timeline[7] = %+v, want failing rule_result[0]", resp.Timeline[7])
	}
}

func TestTimelineDropBeforeRetryWithSubsecondRunStart(t *testing.T) {
	runStart := time.Date(2027, 1, 1, 12, 0, 0, 500_000_000, time.UTC)
	runEnd := runStart.Add(400 * time.Millisecond)
	unixSec := strconv.FormatInt(runStart.Unix(), 10)

	t.Run("precise SentAt keeps dropped attempt before retry", func(t *testing.T) {
		dropAt := runStart.Add(5 * time.Millisecond)
		retryAt := runStart.Add(55 * time.Millisecond)
		effectAt := runStart.Add(80 * time.Millisecond)

		res := &runner.Result{
			Plan: &plan.Plan{
				Seed: 1,
				Schedule: []plan.DeliveryStep{
					{Order: 1, EventID: "evt_1", CopyIndex: 0},
				},
			},
			EventsSent: 1,
			Deliveries: []sink.Record{
				{Effect: sink.EffectShipment, OrderID: "ord_1", ReceivedAt: effectAt},
			},
			UniqueEffects: []sink.Record{
				{Effect: sink.EffectShipment, OrderID: "ord_1", ReceivedAt: effectAt},
			},
			SendResults: []provider.DeliveryResult{
				{
					Attempts: []provider.Attempt{
						{Number: 1, SentAt: dropAt, Err: "injected drop_request"},
						{Number: 2, Timestamp: unixSec, SentAt: retryAt, StatusCode: 200, Duration: 10 * time.Millisecond},
					},
				},
			},
			RuleResults: []rules.Result{
				{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: true, Message: "ok"},
			},
			Passed: true,
		}

		resp := BuildRunResponse(PresetFixed, 1, res, runStart, runEnd)
		if len(resp.Timeline) != 4 {
			t.Fatalf("timeline len = %d, want 4", len(resp.Timeline))
		}
		if resp.Timeline[0].Kind != "webhook_attempt" || resp.Timeline[0].Attempt != 1 || resp.Timeline[0].Message != "injected drop_request" {
			t.Fatalf("timeline[0] = %+v, want dropped attempt 1 first", resp.Timeline[0])
		}
		if resp.Timeline[0].Timestamp != "" {
			t.Fatalf("timeline[0].Timestamp = %q, want empty for unsent drop_request", resp.Timeline[0].Timestamp)
		}
		if resp.Timeline[1].Kind != "webhook_attempt" || resp.Timeline[1].Attempt != 2 || resp.Timeline[1].StatusCode != 200 {
			t.Fatalf("timeline[1] = %+v, want retry attempt 2 second", resp.Timeline[1])
		}
		if resp.Timeline[1].Timestamp != retryAt.Format(time.RFC3339Nano) {
			t.Fatalf("timeline[1].Timestamp = %q, want %q", resp.Timeline[1].Timestamp, retryAt.Format(time.RFC3339Nano))
		}
		if resp.Timeline[2].Kind != "effect_delivery" || resp.Timeline[2].OrderID != "ord_1" {
			t.Fatalf("timeline[2] = %+v, want effect_delivery third", resp.Timeline[2])
		}
		if resp.Timeline[3].Kind != "rule_result" {
			t.Fatalf("timeline[3] = %+v, want rule_result last", resp.Timeline[3])
		}
	})

	t.Run("legacy attempt without SentAt keeps dropped attempt before same-second retry", func(t *testing.T) {
		res := &runner.Result{
			Plan: &plan.Plan{
				Seed: 1,
				Schedule: []plan.DeliveryStep{
					{Order: 1, EventID: "evt_1", CopyIndex: 0},
				},
			},
			EventsSent: 1,
			SendResults: []provider.DeliveryResult{
				{
					Attempts: []provider.Attempt{
						{Number: 1, Err: "injected drop_request"},
						{Number: 2, Timestamp: unixSec, StatusCode: 200},
					},
				},
			},
		}

		resp := BuildRunResponse(PresetFixed, 1, res, runStart, runEnd)
		if len(resp.Timeline) != 2 {
			t.Fatalf("timeline len = %d, want 2", len(resp.Timeline))
		}
		if resp.Timeline[0].Attempt != 1 || resp.Timeline[0].Timestamp != "" {
			t.Fatalf("timeline[0] = %+v, want attempt 1 with empty timestamp", resp.Timeline[0])
		}
		if resp.Timeline[1].Attempt != 2 || resp.Timeline[1].StatusCode != 200 {
			t.Fatalf("timeline[1] = %+v, want attempt 2", resp.Timeline[1])
		}
	})
}

func TestTimelineSameSecondCausalInterleaving(t *testing.T) {
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	unixSec := strconv.FormatInt(base.Unix(), 10)

	evt1At := base.Add(100 * time.Millisecond)
	ship1At := base.Add(120 * time.Millisecond)
	evt2At := base.Add(150 * time.Millisecond)
	ship2At := base.Add(170 * time.Millisecond)
	equalAt := base.Add(200 * time.Millisecond)
	ruleAt := base.Add(470 * time.Millisecond)

	res := &runner.Result{
		Plan: &plan.Plan{
			Seed: 1,
			Schedule: []plan.DeliveryStep{
				{Order: 1, EventID: "evt_1", CopyIndex: 0},
				{Order: 2, EventID: "evt_2", CopyIndex: 0},
				{Order: 3, EventID: "evt_3", CopyIndex: 0},
			},
		},
		EventsSent: 3,
		Deliveries: []sink.Record{
			{Effect: sink.EffectShipment, OrderID: "ord_2", ReceivedAt: ship2At},
			{Effect: sink.EffectReceiptEmail, OrderID: "ord_3", ReceivedAt: equalAt},
			{Effect: sink.EffectShipment, OrderID: "ord_1", ReceivedAt: ship1At},
		},
		UniqueEffects: []sink.Record{
			{Effect: sink.EffectShipment, OrderID: "ord_1", ReceivedAt: ship1At},
			{Effect: sink.EffectShipment, OrderID: "ord_2", ReceivedAt: ship2At},
			{Effect: sink.EffectReceiptEmail, OrderID: "ord_3", ReceivedAt: equalAt},
		},
		SendResults: []provider.DeliveryResult{
			{Attempts: []provider.Attempt{{Number: 1, Timestamp: unixSec, SentAt: evt1At, StatusCode: 200}}},
			{Attempts: []provider.Attempt{{Number: 1, Timestamp: unixSec, SentAt: evt2At, StatusCode: 200}}},
			{Attempts: []provider.Attempt{{Number: 1, Timestamp: unixSec, SentAt: equalAt, StatusCode: 200}}},
		},
		RuleResults: []rules.Result{
			{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: true, Message: "ok"},
		},
		Passed: true,
	}

	resp := BuildRunResponse(PresetFixed, 1, res, base.Add(50*time.Millisecond), ruleAt)
	if len(resp.Timeline) != 7 {
		t.Fatalf("timeline len = %d, want 7", len(resp.Timeline))
	}

	wantOrder := []struct {
		kind    string
		eventID string
		orderID string
	}{
		{kind: "webhook_attempt", eventID: "evt_1"},
		{kind: "effect_delivery", orderID: "ord_1"},
		{kind: "webhook_attempt", eventID: "evt_2"},
		{kind: "effect_delivery", orderID: "ord_2"},
		{kind: "webhook_attempt", eventID: "evt_3"},
		{kind: "effect_delivery", orderID: "ord_3"},
		{kind: "rule_result"},
	}

	for i, want := range wantOrder {
		got := resp.Timeline[i]
		if got.Kind != want.kind || got.EventID != want.eventID || got.OrderID != want.orderID {
			t.Fatalf("timeline[%d] = %+v, want kind=%q event_id=%q order_id=%q", i, got, want.kind, want.eventID, want.orderID)
		}
	}
}
