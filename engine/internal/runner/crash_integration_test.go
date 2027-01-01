package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/provider"
)

type fakeCrashController struct {
	mu      sync.Mutex
	kills   int
	starts  int
	down    atomic.Bool
	onKill  func()
	onStart func()
}

func (f *fakeCrashController) Kill(_ context.Context) error {
	f.mu.Lock()
	f.kills++
	f.mu.Unlock()
	f.down.Store(true)
	if f.onKill != nil {
		f.onKill()
	}
	return nil
}

func (f *fakeCrashController) Start(_ context.Context) error {
	f.mu.Lock()
	f.starts++
	f.mu.Unlock()
	f.down.Store(false)
	if f.onStart != nil {
		f.onStart()
	}
	return nil
}

func TestRunCleanCrashBeforeAndAfterBuggyVsFixed(t *testing.T) {
	const secret = "crash-secret"
	events := testEventsWithRaw()

	tests := []struct {
		name           string
		fixed          bool
		when           string
		wantPassed     bool
		wantShipUnique int
	}{
		{name: "buggy crash before recovers cleanly", fixed: false, when: crash.PhaseBefore, wantPassed: true, wantShipUnique: 1},
		{name: "buggy crash after ships twice", fixed: false, when: crash.PhaseAfter, wantPassed: false, wantShipUnique: 2},
		{name: "fixed crash before recovers cleanly", fixed: true, when: crash.PhaseBefore, wantPassed: true, wantShipUnique: 1},
		{name: "fixed crash after deduplicates on resend", fixed: true, when: crash.PhaseAfter, wantPassed: true, wantShipUnique: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sinkAddr := freeLocalAddr(t)
			ctrl := &fakeCrashController{}

			var (
				mu        sync.Mutex
				orders    = map[string]string{}
				processed = map[string]bool{}
				pending   []string
			)

			sendEffect := func(kind, orderID, key string) error {
				body := []byte(fmt.Sprintf(`{"order_id":%q}`, orderID))
				req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/"+kind, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if key != "" {
					req.Header.Set("Idempotency-Key", key)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return err
				}
				_ = resp.Body.Close()
				if resp.StatusCode >= 300 {
					return fmt.Errorf("HTTP %d", resp.StatusCode)
				}
				return nil
			}

			// For fixed mode, simulate outbox worker retrying pending effects after restart.
			ctrl.onStart = func() {
				if !tc.fixed {
					return
				}
				go func() {
					mu.Lock()
					queue := append([]string(nil), pending...)
					mu.Unlock()
					for _, orderID := range queue {
						if err := sendEffect("shipment", orderID, orderID+":shipment"); err != nil {
							return
						}
						if err := sendEffect("receipt_email", orderID, orderID+":receipt_email"); err != nil {
							return
						}
					}
					mu.Lock()
					pending = nil
					mu.Unlock()
				}()
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if ctrl.down.Load() && r.URL.Path != "/__test__/reset" {
					http.Error(w, "service down", http.StatusServiceUnavailable)
					return
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/__test__/reset":
					var body resetRequest
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					orders = map[string]string{}
					processed = map[string]bool{}
					pending = nil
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

					if tc.fixed {
						mu.Lock()
						if processed[ev.ID] {
							mu.Unlock()
							_, _ = w.Write([]byte(`{"received":true}`))
							return
						}
						processed[ev.ID] = true
						st := orders[ev.Data.OrderID]
						if ev.Type == config.EventPaymentSucceeded && st == "pending" {
							orders[ev.Data.OrderID] = "paid"
							pending = append(pending, ev.Data.OrderID)
						} else if ev.Type == config.EventPaymentRefunded && (st == "pending" || st == "paid") {
							orders[ev.Data.OrderID] = "refunded"
							// Cancel any pending outbox items for this order.
							var kept []string
							for _, oid := range pending {
								if oid != ev.Data.OrderID {
									kept = append(kept, oid)
								}
							}
							pending = kept
						}
						shouldFlush := ev.Data.OrderID == "ord_1" && ev.Type == config.EventPaymentSucceeded
						mu.Unlock()

						// Return 200 immediately (like handleFixed), then trigger async outbox flush.
						_, _ = w.Write([]byte(`{"received":true}`))
						if shouldFlush {
							go func() {
								time.Sleep(15 * time.Millisecond)
								_ = sendEffect("shipment", "ord_1", "ord_1:shipment")
								if !ctrl.down.Load() {
									_ = sendEffect("receipt_email", "ord_1", "ord_1:receipt_email")
								}
							}()
						}
						return
					}

					// Buggy handler: sends keyless effects before updating processed_events/orders.
					mu.Lock()
					seen := processed[ev.ID]
					mu.Unlock()
					if seen {
						_, _ = w.Write([]byte(`{"received":true}`))
						return
					}
					if ev.Type == config.EventPaymentSucceeded {
						if err := sendEffect("shipment", ev.Data.OrderID, ""); err != nil {
							http.Error(w, err.Error(), http.StatusInternalServerError)
							return
						}
						if err := sendEffect("receipt_email", ev.Data.OrderID, ""); err != nil {
							http.Error(w, err.Error(), http.StatusInternalServerError)
							return
						}
						mu.Lock()
						orders[ev.Data.OrderID] = "paid"
						processed[ev.Data.OrderID] = true
						mu.Unlock()
					} else {
						mu.Lock()
						orders[ev.Data.OrderID] = "refunded"
						processed[ev.Data.OrderID] = true
						mu.Unlock()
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
				}
			}))
			defer srv.Close()

			cfg := &config.Config{
				Target: srv.URL + "/webhooks/payments",
				Reset:  srv.URL + "/__test__/reset",
				State:  srv.URL + "/__test__/state",
				Health: srv.URL + "/health",
				Sink:   sinkAddr,
				Rules:  testRules(),
			}

			res, err := RunClean(context.Background(), cfg, events, secret, Options{
				SettleQuiet:         60 * time.Millisecond,
				SettleTimeout:       500 * time.Millisecond,
				ProviderBaseBackoff: time.Millisecond,
				Crash: &CrashOptions{
					Spec:       crash.Spec{Effect: "shipment", OrderID: "ord_1", When: tc.when},
					Controller: ctrl,
				},
			})
			if err != nil {
				t.Fatalf("RunClean crash error: %v", err)
			}
			if !res.CrashTriggered || !res.Restarted {
				t.Fatalf("expected crash & restart, got triggered=%v restarted=%v", res.CrashTriggered, res.Restarted)
			}
			if ctrl.kills != 1 || ctrl.starts != 1 {
				t.Fatalf("kills=%d starts=%d, want 1/1", ctrl.kills, ctrl.starts)
			}
			if res.Passed != tc.wantPassed {
				t.Fatalf("Passed = %v, want %v (rules=%+v)", res.Passed, tc.wantPassed, res.RuleResults)
			}
			shipUnique := 0
			for _, rec := range res.UniqueEffects {
				if rec.Effect == "shipment" && rec.OrderID == "ord_1" {
					shipUnique++
				}
			}
			if shipUnique != tc.wantShipUnique {
				t.Fatalf("unique ord_1 shipments = %d, want %d (deliveries=%+v)", shipUnique, tc.wantShipUnique, res.Deliveries)
			}
		})
	}
}

func TestRunPlanDropResponseTriggersCrashRestart(t *testing.T) {
	const secret = "drop-crash-secret"
	sinkAddr := freeLocalAddr(t)
	ctrl := &fakeCrashController{}
	var attempt2SawDown atomic.Bool
	var webhookHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test__/reset", "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/webhooks/payments":
			hit := webhookHits.Add(1)
			if ctrl.down.Load() {
				if hit >= 2 {
					attempt2SawDown.Store(true)
				}
				http.Error(w, "service down", http.StatusServiceUnavailable)
				return
			}
			// Simulate buggy handler sending shipment before completing webhook.
			req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = resp.Body.Close()
			_, _ = w.Write([]byte(`{"received":true}`))
		case "/__test__/state":
			_, _ = w.Write([]byte(`{"orders":{"ord_1":{"status":"paid"}}}`))
		}
	}))
	defer srv.Close()

	events := []config.Event{testEventsWithRaw()[0]}
	faults := []plan.Fault{{ID: "f1", Type: plan.FaultDropResponse, EventID: "evt_1", Attempt: 1}}
	p := &plan.Plan{
		Seed:        1,
		MaxAttempts: 3,
		Profile:     plan.Profile{MaxAttempts: 3, MinFaults: 1, MaxFaults: 1, AllowDropResponse: true},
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
		Rules:  []config.Rule{{Type: config.RuleAtMostOnce, Effect: "shipment", Key: "order_id"}},
	}

	res, err := RunPlan(context.Background(), cfg, events, secret, p, Options{
		SettleQuiet:         30 * time.Millisecond,
		SettleTimeout:       200 * time.Millisecond,
		ProviderBaseBackoff: time.Millisecond,
		Crash: &CrashOptions{
			Spec:       crash.Spec{Effect: "shipment", OrderID: "ord_1", When: crash.PhaseAfter},
			Controller: ctrl,
		},
	})
	if err != nil {
		t.Fatalf("RunPlan failed: %v", err)
	}
	if attempt2SawDown.Load() {
		t.Fatal("attempt 2 fired while service was still down; ensureRestarted was not called in drop_response branch")
	}
	if !res.CrashTriggered || !res.Restarted || ctrl.kills != 1 || ctrl.starts != 1 {
		t.Fatalf("unexpected crash state: triggered=%v restarted=%v kills=%d starts=%d", res.CrashTriggered, res.Restarted, ctrl.kills, ctrl.starts)
	}
	if res.Passed {
		t.Fatal("expected buggy double shipment to fail at_most_once rule")
	}
}
