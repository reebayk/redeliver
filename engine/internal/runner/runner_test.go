package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/provider"
)

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func sampleEvents() []config.Event {
	raw1 := json.RawMessage(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`)
	raw2 := json.RawMessage(`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":1800}}`)
	raw3 := json.RawMessage(`{"id":"evt_3","type":"payment.refunded","data":{"order_id":"ord_2","amount_cents":1800}}`)
	return []config.Event{
		{ID: "evt_1", Type: config.EventPaymentSucceeded, Data: config.EventData{OrderID: "ord_1", AmountCents: 1200}, Raw: raw1},
		{ID: "evt_2", Type: config.EventPaymentSucceeded, Data: config.EventData{OrderID: "ord_2", AmountCents: 1800}, Raw: raw2},
		{ID: "evt_3", Type: config.EventPaymentRefunded, Data: config.EventData{OrderID: "ord_2", AmountCents: 1800}, Raw: raw3},
	}
}

func TestRunCleanSuccess(t *testing.T) {
	const secret = "runner-test-secret"
	sinkAddr := freeLocalAddr(t)

	var (
		mu             sync.Mutex
		orderSteps     []string
		resetOrders    []fixtureOrder
		receivedEvents []string
		badSigs        int
	)

	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test__/reset":
			var body resetRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad reset json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			orderSteps = append(orderSteps, "reset")
			resetOrders = body.Orders
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))

		case r.Method == http.MethodGet && r.URL.Path == "/health":
			mu.Lock()
			orderSteps = append(orderSteps, "health")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))

		case r.Method == http.MethodPost && r.URL.Path == "/webhooks/payments":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read error", http.StatusInternalServerError)
				return
			}
			ts := r.Header.Get("X-Timestamp")
			sig := r.Header.Get("X-Signature")
			if sig != provider.Sign(secret, ts, raw) {
				mu.Lock()
				badSigs++
				mu.Unlock()
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}

			var ev struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Data struct {
					OrderID string `json:"order_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				http.Error(w, "bad event", http.StatusBadRequest)
				return
			}

			mu.Lock()
			orderSteps = append(orderSteps, "event:"+ev.ID)
			receivedEvents = append(receivedEvents, string(raw))
			mu.Unlock()

			// Simulate emitting shipment + receipt_email effects for ord_1,
			// including a duplicate delivery to confirm sink deduplication.
			if ev.Type == config.EventPaymentSucceeded && ev.Data.OrderID == "ord_1" {
				for _, kind := range []string{"shipment", "shipment", "receipt_email"} {
					req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/"+kind, bytes.NewReader([]byte(`{"order_id":"ord_1"}`)))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Idempotency-Key", "ord_1:"+kind)
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						http.Error(w, "sink error: "+err.Error(), http.StatusBadGateway)
						return
					}
					_ = resp.Body.Close()
				}
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"received":true}`))

		case r.Method == http.MethodGet && r.URL.Path == "/__test__/state":
			mu.Lock()
			orderSteps = append(orderSteps, "state")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"orders":{"ord_1":{"status":"paid"},"ord_2":{"status":"refunded"}}}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer store.Close()

	cfg := &config.Config{
		Target: store.URL + "/webhooks/payments",
		Reset:  store.URL + "/__test__/reset",
		State:  store.URL + "/__test__/state",
		Health: store.URL + "/health",
		Sink:   sinkAddr,
	}

	events := sampleEvents()
	res, err := RunClean(context.Background(), cfg, events, secret, Options{
		SettleQuiet:   60 * time.Millisecond,
		SettleTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("RunClean failed: %v", err)
	}

	if badSigs != 0 {
		t.Fatalf("bad signatures observed = %d, want 0", badSigs)
	}
	if res.EventsSent != len(events) {
		t.Fatalf("EventsSent = %d, want %d", res.EventsSent, len(events))
	}
	if len(res.Deliveries) != 3 {
		t.Fatalf("Deliveries = %d, want 3", len(res.Deliveries))
	}
	if len(res.UniqueEffects) != 2 {
		t.Fatalf("UniqueEffects = %d, want 2", len(res.UniqueEffects))
	}

	wantSteps := []string{"reset", "health", "event:evt_1", "event:evt_2", "event:evt_3", "state"}
	if strings.Join(orderSteps, ",") != strings.Join(wantSteps, ",") {
		t.Fatalf("steps = %v, want %v", orderSteps, wantSteps)
	}
	if len(resetOrders) != 2 || resetOrders[0].ID != "ord_1" || resetOrders[0].TotalCents != 1200 || resetOrders[1].ID != "ord_2" || resetOrders[1].TotalCents != 1800 {
		t.Fatalf("resetOrders = %+v, want ord_1(1200) and ord_2(1800)", resetOrders)
	}
	for i, ev := range events {
		if receivedEvents[i] != string(ev.Raw) {
			t.Fatalf("event %d raw mismatch: got %q, want %q", i, receivedEvents[i], string(ev.Raw))
		}
	}
	if !strings.Contains(string(res.State), `"ord_1":{"status":"paid"}`) {
		t.Fatalf("unexpected state JSON: %s", string(res.State))
	}
}

func TestRunCleanErrors(t *testing.T) {
	tests := []struct {
		name      string
		secret    string
		handler   http.HandlerFunc
		wantInErr string
	}{
		{
			name:      "empty secret",
			secret:    "",
			handler:   func(w http.ResponseWriter, r *http.Request) {},
			wantInErr: "secret is empty",
		},
		{
			name:   "reset returns 500",
			secret: "s",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/__test__/reset" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			wantInErr: "reset store",
		},
		{
			name:   "health returns 503",
			secret: "s",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			wantInErr: "check health",
		},
		{
			name:   "webhook rejects bad signature",
			secret: "s",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/webhooks/payments" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			wantInErr: "HTTP 401",
		},
		{
			name:   "state returns invalid json",
			secret: "s",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/__test__/state" {
					_, _ = w.Write([]byte("not-json"))
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			wantInErr: "invalid JSON",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			cfg := &config.Config{
				Target: srv.URL + "/webhooks/payments",
				Reset:  srv.URL + "/__test__/reset",
				State:  srv.URL + "/__test__/state",
				Health: srv.URL + "/health",
				Sink:   freeLocalAddr(t),
			}
			_, err := RunClean(context.Background(), cfg, sampleEvents(), tc.secret, Options{
				SettleQuiet:   20 * time.Millisecond,
				SettleTimeout: 100 * time.Millisecond,
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantInErr)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantInErr)
			}
		})
	}
}

func TestRunCleanClearsStaleEffectsFromPreviousRun(t *testing.T) {
	const secret = "runner-stale-secret"
	sinkAddr := freeLocalAddr(t)
	var runNumber int

	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test__/reset":
			runNumber++
			if runNumber == 2 {
				// Simulate a stale effect sent by an in-flight worker from run 1
				// arriving at the new run's sink before reset commits.
				req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/shipment", bytes.NewReader([]byte(`{"order_id":"ord_stale"}`)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "ord_stale:shipment")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					http.Error(w, "stale sink call failed: "+err.Error(), http.StatusBadGateway)
					return
				}
				_ = resp.Body.Close()
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/webhooks/payments":
			raw, _ := io.ReadAll(r.Body)
			if r.Header.Get("X-Signature") != provider.Sign(secret, r.Header.Get("X-Timestamp"), raw) {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/receipt_email", bytes.NewReader([]byte(`{"order_id":"ord_1"}`)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "ord_1:receipt_email")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				http.Error(w, "sink error: "+err.Error(), http.StatusBadGateway)
				return
			}
			_ = resp.Body.Close()
			_, _ = w.Write([]byte(`{"received":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/__test__/state":
			_, _ = w.Write([]byte(`{"orders":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer store.Close()

	cfg := &config.Config{
		Target: store.URL + "/webhooks/payments",
		Reset:  store.URL + "/__test__/reset",
		State:  store.URL + "/__test__/state",
		Health: store.URL + "/health",
		Sink:   sinkAddr,
	}
	events := []config.Event{
		{
			ID:   "evt_1",
			Type: config.EventPaymentSucceeded,
			Data: config.EventData{OrderID: "ord_1", AmountCents: 1200},
			Raw:  json.RawMessage(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`),
		},
	}
	opts := Options{SettleQuiet: 40 * time.Millisecond, SettleTimeout: 300 * time.Millisecond}

	res1, err := RunClean(context.Background(), cfg, events, secret, opts)
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if len(res1.UniqueEffects) != 1 || res1.UniqueEffects[0].OrderID != "ord_1" {
		t.Fatalf("run 1 unique effects = %+v, want single ord_1 effect", res1.UniqueEffects)
	}

	res2, err := RunClean(context.Background(), cfg, events, secret, opts)
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if len(res2.Deliveries) != 1 || len(res2.UniqueEffects) != 1 {
		t.Fatalf("run 2 deliveries=%d unique=%d, want 1/1 (stale effect must be cleared)", len(res2.Deliveries), len(res2.UniqueEffects))
	}
	if res2.UniqueEffects[0].OrderID != "ord_1" || res2.UniqueEffects[0].Effect != "receipt_email" {
		t.Fatalf("run 2 unexpected effect: %+v", res2.UniqueEffects[0])
	}
}
