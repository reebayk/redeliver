package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/provider"
)

func testRules() []config.Rule {
	return []config.Rule{
		{Type: config.RuleAtMostOnce, Effect: "shipment", Key: "order_id"},
		{Type: config.RuleAtMostOnce, Effect: "receipt_email", Key: "order_id"},
		{Type: config.RuleExactlyOnce, Effect: "shipment", Key: "order_id", Only: []string{"ord_1"}},
		{Type: config.RuleFinalState, Path: "orders.ord_2.status", Equals: "refunded"},
	}
}

func testEventsWithRaw() []config.Event {
	return []config.Event{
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
		{
			ID:   "evt_3",
			Type: config.EventPaymentRefunded,
			Data: config.EventData{OrderID: "ord_2", AmountCents: 1800},
			Raw:  json.RawMessage(`{"id":"evt_3","type":"payment.refunded","data":{"order_id":"ord_2","amount_cents":1800}}`),
		},
	}
}

// newSimulatedStore models either buggy or fixed handler semantics against an in-memory map.
func newSimulatedStore(t *testing.T, secret, sinkAddr string, fixed bool, onCheck func(eventID string)) (*httptest.Server, func() []string) {
	t.Helper()
	var (
		mu        sync.Mutex
		orders    = map[string]string{}
		processed = map[string]bool{}
		arrivals  []string
	)

	sendEffect := func(kind, orderID, key string) {
		body := []byte(fmt.Sprintf(`{"order_id":%q}`, orderID))
		req, err := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/"+kind, bytes.NewReader(body))
		if err != nil {
			t.Errorf("build effect request %s/%s: %v", kind, orderID, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("send effect %s/%s: %v", kind, orderID, err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			t.Errorf("effect %s/%s returned HTTP %d", kind, orderID, resp.StatusCode)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test__/reset":
			var body resetRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			orders = map[string]string{}
			processed = map[string]bool{}
			arrivals = nil
			for _, o := range body.Orders {
				orders[o.ID] = "pending"
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))

		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))

		case r.Method == http.MethodPost && r.URL.Path == "/webhooks/payments":
			raw, _ := io.ReadAll(r.Body)
			if r.Header.Get("X-Signature") != provider.Sign(secret, r.Header.Get("X-Timestamp"), raw) {
				http.Error(w, "bad sig", http.StatusUnauthorized)
				return
			}
			var ev struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Data struct {
					OrderID string `json:"order_id"`
				} `json:"data"`
			}
			_ = json.Unmarshal(raw, &ev)

			mu.Lock()
			arrivals = append(arrivals, ev.ID)
			mu.Unlock()

			if fixed {
				mu.Lock()
				if processed[ev.ID] {
					mu.Unlock()
					_, _ = w.Write([]byte(`{"received":true}`))
					return
				}
				processed[ev.ID] = true
				st := orders[ev.Data.OrderID]
				if ev.Type == config.EventPaymentSucceeded {
					if st == "pending" {
						orders[ev.Data.OrderID] = "paid"
						mu.Unlock()
						sendEffect("shipment", ev.Data.OrderID, ev.Data.OrderID+":shipment")
						sendEffect("receipt_email", ev.Data.OrderID, ev.Data.OrderID+":receipt_email")
						_, _ = w.Write([]byte(`{"received":true}`))
						return
					}
				} else if st == "pending" || st == "paid" {
					orders[ev.Data.OrderID] = "refunded"
				}
				mu.Unlock()
			} else {
				// Deliberately mirror buggy.ts: check-then-act, keyless effects, unconditional overwrite.
				mu.Lock()
				seen := processed[ev.ID]
				mu.Unlock()
				if seen {
					_, _ = w.Write([]byte(`{"received":true}`))
					return
				}
				if onCheck != nil {
					onCheck(ev.ID)
				}
				if ev.Type == config.EventPaymentSucceeded {
					sendEffect("shipment", ev.Data.OrderID, "")
					sendEffect("receipt_email", ev.Data.OrderID, "")
					mu.Lock()
					orders[ev.Data.OrderID] = "paid"
					processed[ev.ID] = true
					mu.Unlock()
				} else {
					mu.Lock()
					orders[ev.Data.OrderID] = "refunded"
					processed[ev.ID] = true
					mu.Unlock()
				}
			}
			_, _ = w.Write([]byte(`{"received":true}`))

		case r.Method == http.MethodGet && r.URL.Path == "/__test__/state":
			mu.Lock()
			outOrders := map[string]map[string]string{}
			for id, st := range orders {
				outOrders[id] = map[string]string{"id": id, "status": st}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": outOrders})

		default:
			http.NotFound(w, r)
		}
	}))

	getArrivals := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(arrivals))
		copy(out, arrivals)
		return out
	}
	return srv, getArrivals
}

func TestRunPlanBuggyVsFixedOnReorder(t *testing.T) {
	const secret = "plan-secret"
	events := testEventsWithRaw()
	faults := []plan.Fault{
		{ID: "f1", Type: plan.FaultReorder, EventID: "evt_2", SwapWith: "evt_3"},
	}
	p := &plan.Plan{
		Seed:        1,
		MaxAttempts: 5,
		Profile:     plan.DefaultProfile(),
		Events:      []string{"evt_1", "evt_2", "evt_3"},
		Faults:      faults,
		Schedule:    plan.BuildSchedule([]string{"evt_1", "evt_2", "evt_3"}, faults),
	}

	opts := Options{SettleQuiet: 40 * time.Millisecond, SettleTimeout: 300 * time.Millisecond}

	// Buggy handler overwrites refunded -> paid; final_state rule must fail.
	buggyAddr := freeLocalAddr(t)
	buggySrv, _ := newSimulatedStore(t, secret, buggyAddr, false, nil)
	defer buggySrv.Close()
	buggyCfg := &config.Config{
		Target: buggySrv.URL + "/webhooks/payments",
		Reset:  buggySrv.URL + "/__test__/reset",
		State:  buggySrv.URL + "/__test__/state",
		Health: buggySrv.URL + "/health",
		Sink:   buggyAddr,
		Rules:  testRules(),
	}
	buggyRes, err := RunPlan(context.Background(), buggyCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("buggy RunPlan error: %v", err)
	}
	if buggyRes.Passed {
		t.Fatalf("expected buggy handler to fail final_state rule on reorder, got passed=true: %+v", buggyRes.RuleResults)
	}

	// Fixed handler keeps ord_2 refunded; all rules must pass.
	fixedAddr := freeLocalAddr(t)
	fixedSrv, _ := newSimulatedStore(t, secret, fixedAddr, true, nil)
	defer fixedSrv.Close()
	fixedCfg := &config.Config{
		Target: fixedSrv.URL + "/webhooks/payments",
		Reset:  fixedSrv.URL + "/__test__/reset",
		State:  fixedSrv.URL + "/__test__/state",
		Health: fixedSrv.URL + "/health",
		Sink:   fixedAddr,
		Rules:  testRules(),
	}
	fixedRes, err := RunPlan(context.Background(), fixedCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("fixed RunPlan error: %v", err)
	}
	if !fixedRes.Passed {
		t.Fatalf("expected fixed handler to pass on reorder, got failures: %+v", fixedRes.RuleResults)
	}
}

func TestRunPlanBuggyVsFixedOnConcurrentDuplicate(t *testing.T) {
	const secret = "concurrent-secret"
	events := testEventsWithRaw()
	faults := []plan.Fault{
		{ID: "f1", Type: plan.FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_1"},
	}
	p := &plan.Plan{
		Seed:        2,
		MaxAttempts: 5,
		Profile:     plan.DefaultProfile(),
		Events:      []string{"evt_1", "evt_2", "evt_3"},
		Faults:      faults,
		Schedule:    plan.BuildSchedule([]string{"evt_1", "evt_2", "evt_3"}, faults),
	}
	opts := Options{SettleQuiet: 40 * time.Millisecond, SettleTimeout: 300 * time.Millisecond}

	// Deterministic barrier proving both concurrent evt_1 requests pass the buggy check-then-act together.
	var entered atomic.Int32
	bothIn := make(chan struct{})
	onCheck := func(eventID string) {
		if eventID != "evt_1" {
			return
		}
		if entered.Add(1) == 2 {
			close(bothIn)
			return
		}
		select {
		case <-bothIn:
		case <-time.After(2 * time.Second):
		}
	}

	buggyAddr := freeLocalAddr(t)
	buggySrv, _ := newSimulatedStore(t, secret, buggyAddr, false, onCheck)
	defer buggySrv.Close()
	buggyCfg := &config.Config{
		Target: buggySrv.URL + "/webhooks/payments",
		Reset:  buggySrv.URL + "/__test__/reset",
		State:  buggySrv.URL + "/__test__/state",
		Health: buggySrv.URL + "/health",
		Sink:   buggyAddr,
		Rules:  testRules(),
	}
	buggyRes, err := RunPlan(context.Background(), buggyCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("buggy RunPlan error: %v", err)
	}
	if buggyRes.Passed {
		t.Fatalf("expected buggy handler to fail at_most_once on concurrent duplicate, got passed=true")
	}
	if buggyRes.RuleResults[0].Passed {
		t.Fatalf("expected shipment at_most_once failure, got %+v", buggyRes.RuleResults[0])
	}

	fixedAddr := freeLocalAddr(t)
	fixedSrv, _ := newSimulatedStore(t, secret, fixedAddr, true, nil)
	defer fixedSrv.Close()
	fixedCfg := &config.Config{
		Target: fixedSrv.URL + "/webhooks/payments",
		Reset:  fixedSrv.URL + "/__test__/reset",
		State:  fixedSrv.URL + "/__test__/state",
		Health: fixedSrv.URL + "/health",
		Sink:   fixedAddr,
		Rules:  testRules(),
	}
	fixedRes, err := RunPlan(context.Background(), fixedCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("fixed RunPlan error: %v", err)
	}
	if !fixedRes.Passed {
		t.Fatalf("expected fixed handler to pass concurrent duplicate, got %+v", fixedRes.RuleResults)
	}
}

func TestRunPlanDelayOvertakesSubsequentEvent(t *testing.T) {
	const secret = "delay-secret"
	events := testEventsWithRaw()
	faults := []plan.Fault{
		{ID: "f1", Type: plan.FaultDelay, EventID: "evt_2", DelayMS: 120},
	}
	p := &plan.Plan{
		Seed:        3,
		MaxAttempts: 5,
		Profile:     plan.DefaultProfile(),
		Events:      []string{"evt_1", "evt_2", "evt_3"},
		Faults:      faults,
		Schedule:    plan.BuildSchedule([]string{"evt_1", "evt_2", "evt_3"}, faults),
	}
	opts := Options{SettleQuiet: 40 * time.Millisecond, SettleTimeout: 300 * time.Millisecond}

	// Buggy handler: evt_3 arrives before delayed evt_2 and gets overwritten to paid.
	buggyAddr := freeLocalAddr(t)
	buggySrv, buggyArrivals := newSimulatedStore(t, secret, buggyAddr, false, nil)
	defer buggySrv.Close()
	buggyCfg := &config.Config{
		Target: buggySrv.URL + "/webhooks/payments",
		Reset:  buggySrv.URL + "/__test__/reset",
		State:  buggySrv.URL + "/__test__/state",
		Health: buggySrv.URL + "/health",
		Sink:   buggyAddr,
		Rules:  testRules(),
	}
	buggyRes, err := RunPlan(context.Background(), buggyCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("buggy RunPlan error: %v", err)
	}
	if got := strings.Join(buggyArrivals(), ","); got != "evt_1,evt_3,evt_2" {
		t.Fatalf("buggy arrival order = %s, want evt_1,evt_3,evt_2", got)
	}
	if buggyRes.Passed {
		t.Fatalf("expected buggy handler to fail final_state when delayed evt_2 overtakes evt_3")
	}

	// Fixed handler: evt_3 arrives first, delayed evt_2 does not overwrite refunded.
	fixedAddr := freeLocalAddr(t)
	fixedSrv, fixedArrivals := newSimulatedStore(t, secret, fixedAddr, true, nil)
	defer fixedSrv.Close()
	fixedCfg := &config.Config{
		Target: fixedSrv.URL + "/webhooks/payments",
		Reset:  fixedSrv.URL + "/__test__/reset",
		State:  fixedSrv.URL + "/__test__/state",
		Health: fixedSrv.URL + "/health",
		Sink:   fixedAddr,
		Rules:  testRules(),
	}
	fixedRes, err := RunPlan(context.Background(), fixedCfg, events, secret, p, opts)
	if err != nil {
		t.Fatalf("fixed RunPlan error: %v", err)
	}
	if got := strings.Join(fixedArrivals(), ","); got != "evt_1,evt_3,evt_2" {
		t.Fatalf("fixed arrival order = %s, want evt_1,evt_3,evt_2", got)
	}
	if !fixedRes.Passed {
		t.Fatalf("expected fixed handler to pass on delay overtake, got %+v", fixedRes.RuleResults)
	}
}

func TestRunPlanDropRequestAndDropResponseSemantics(t *testing.T) {
	const secret = "drop-secret"
	sinkAddr := freeLocalAddr(t)
	var received atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test__/reset", "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/webhooks/payments":
			received.Add(1)
			_, _ = w.Write([]byte(`{"received":true}`))
		case "/__test__/state":
			_, _ = w.Write([]byte(`{"orders":{"ord_1":{"status":"paid"}}}`))
		}
	}))
	defer srv.Close()

	events := []config.Event{testEventsWithRaw()[0]}
	faults := []plan.Fault{
		{ID: "f1", Type: plan.FaultDropRequest, EventID: "evt_1", Attempt: 1},
		{ID: "f2", Type: plan.FaultDropResponse, EventID: "evt_1", Attempt: 2},
	}
	p := &plan.Plan{
		Seed:        7,
		MaxAttempts: 5,
		Profile:     plan.DefaultProfile(),
		Events:      []string{"evt_1"},
		Faults:      faults,
		Schedule:    plan.BuildSchedule([]string{"evt_1"}, faults),
	}

	cfg := &config.Config{
		Target: srv.URL + "/webhooks/payments",
		Reset:  srv.URL + "/__test__/reset",
		State:  srv.URL + "/__test__/state",
		Health: srv.URL + "/health",
		Sink:   sinkAddr,
		Rules:  []config.Rule{{Type: config.RuleFinalState, Path: "orders.ord_1.status", Equals: "paid"}},
	}

	res, err := RunPlan(context.Background(), cfg, events, secret, p, Options{
		SettleQuiet:         20 * time.Millisecond,
		SettleTimeout:       200 * time.Millisecond,
		ProviderBaseBackoff: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("RunPlan failed: %v", err)
	}
	if !res.Passed {
		t.Fatalf("expected rules to pass, got %+v", res.RuleResults)
	}
	// Attempt 1 dropped before send (0 hits); attempt 2 sent & response dropped (1 hit); attempt 3 succeeded (2 hits).
	if got := received.Load(); got != 2 {
		t.Fatalf("store received %d HTTP requests, want 2 (attempt 1 dropped before send)", got)
	}
	if len(res.SendResults[0].Attempts) != 3 {
		t.Fatalf("recorded attempts = %d, want 3", len(res.SendResults[0].Attempts))
	}
}

func TestRunPlanValidationAndDropResponsePreservesError(t *testing.T) {
	events := []config.Event{testEventsWithRaw()[0]}
	p, err := plan.Generate(events, plan.CleanProfile(), 1)
	if err != nil {
		t.Fatalf("generate plan: %v", err)
	}

	t.Run("direct RunPlan rejects empty rules", func(t *testing.T) {
		cfg := &config.Config{
			Target: "http://127.0.0.1:1/webhooks/payments",
			Reset:  "http://127.0.0.1:1/__test__/reset",
			State:  "http://127.0.0.1:1/__test__/state",
			Health: "http://127.0.0.1:1/health",
			Sink:   "127.0.0.1:0",
		}
		_, err := RunPlan(context.Background(), cfg, events, "s", p, Options{})
		if err == nil || !strings.Contains(err.Error(), "rules list is empty") {
			t.Fatalf("err = %v, want empty rules error", err)
		}
	})

	t.Run("rejects ProviderMaxAttempts below plan max_attempts", func(t *testing.T) {
		cfg := &config.Config{
			Target: "http://127.0.0.1:1/webhooks/payments",
			Reset:  "http://127.0.0.1:1/__test__/reset",
			State:  "http://127.0.0.1:1/__test__/state",
			Health: "http://127.0.0.1:1/health",
			Sink:   "127.0.0.1:0",
			Rules:  []config.Rule{{Type: config.RuleFinalState, Path: "orders.ord_1.status", Equals: "paid"}},
		}
		_, err := RunPlan(context.Background(), cfg, events, "s", p, Options{ProviderMaxAttempts: 2})
		if err == nil || !strings.Contains(err.Error(), "must be >= plan max_attempts") {
			t.Fatalf("err = %v, want ProviderMaxAttempts error", err)
		}
	})

	t.Run("drop_response preserves underlying HTTP error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/webhooks/payments" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		dropPlan := &plan.Plan{
			Seed:        1,
			MaxAttempts: 2,
			Profile:     plan.Profile{MaxAttempts: 2, MinFaults: 1, MaxFaults: 1, AllowDropResponse: true},
			Events:      []string{"evt_1"},
			Faults:      []plan.Fault{{ID: "f1", Type: plan.FaultDropResponse, EventID: "evt_1", Attempt: 1}},
		}
		dropPlan.Schedule = plan.BuildSchedule(dropPlan.Events, dropPlan.Faults)

		client := &provider.Client{
			Target:      srv.URL + "/webhooks/payments",
			Secret:      "s",
			MaxAttempts: 1,
		}
		res, err := sendWithFaults(context.Background(), client, events[0].Raw, dropPlan.Schedule[0].Drops, 2, time.Millisecond, time.Now, func(context.Context, time.Duration) error { return nil }, nil)
		if err == nil {
			t.Fatal("expected error from 401")
		}
		if res.Attempts[0].SentAt.IsZero() || res.Attempts[0].SentAt.Location() != time.UTC {
			t.Fatalf("attempt 1 SentAt = %v, want non-zero UTC", res.Attempts[0].SentAt)
		}
		if !strings.Contains(res.Attempts[0].Err, "injected drop_response:") || !strings.Contains(res.Attempts[0].Err, "HTTP 401") {
			t.Fatalf("attempt 1 err = %q, want both drop_response and HTTP 401", res.Attempts[0].Err)
		}
	})

	t.Run("drop_request records UTC SentAt with empty Timestamp", func(t *testing.T) {
		dropAt := time.Date(2027, 1, 1, 12, 0, 0, 250_000_000, time.FixedZone("UTC+5", 5*3600))
		drops := []plan.DropAction{{Attempt: 1, Type: plan.FaultDropRequest}}
		client := &provider.Client{
			Target:      "http://127.0.0.1:1/webhooks/payments",
			Secret:      "s",
			MaxAttempts: 1,
		}
		res, err := sendWithFaults(context.Background(), client, events[0].Raw, drops, 1, time.Millisecond, func() time.Time { return dropAt }, func(context.Context, time.Duration) error { return nil }, nil)
		if err == nil {
			t.Fatal("expected error from drop_request")
		}
		if len(res.Attempts) != 1 {
			t.Fatalf("attempts = %d, want 1", len(res.Attempts))
		}
		att := res.Attempts[0]
		if att.SentAt.IsZero() {
			t.Fatal("attempt 1 SentAt is zero, want non-zero UTC timestamp")
		}
		if att.SentAt.Location() != time.UTC {
			t.Fatalf("attempt 1 SentAt location = %v, want UTC", att.SentAt.Location())
		}
		if !att.SentAt.Equal(dropAt) {
			t.Fatalf("attempt 1 SentAt = %v, want %v", att.SentAt, dropAt)
		}
		if att.Timestamp != "" {
			t.Fatalf("attempt 1 Timestamp = %q, want empty for unsent drop_request", att.Timestamp)
		}
	})
}
