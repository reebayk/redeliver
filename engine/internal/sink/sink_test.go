package sink

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSinkDeduplicatesByIdempotencyKey(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	post := func(path, key, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post %s: %v", path, err)
		}
		return resp
	}

	r1 := post("/effects/shipment", "ord_1:shipment", `{"order_id":"ord_1"}`)
	defer r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("first shipment status = %d, want 200", r1.StatusCode)
	}
	var b1 map[string]any
	_ = json.NewDecoder(r1.Body).Decode(&b1)
	if b1["deduplicated"] != false {
		t.Fatalf("first deduplicated = %v, want false", b1["deduplicated"])
	}

	r2 := post("/effects/shipment", "ord_1:shipment", `{"order_id":"ord_1"}`)
	defer r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("duplicate shipment status = %d, want 200", r2.StatusCode)
	}
	var b2 map[string]any
	_ = json.NewDecoder(r2.Body).Decode(&b2)
	if b2["deduplicated"] != true {
		t.Fatalf("duplicate deduplicated = %v, want true", b2["deduplicated"])
	}

	r3 := post("/effects/receipt_email", "ord_1:receipt_email", `{"order_id":"ord_1"}`)
	defer r3.Body.Close()
	if r3.StatusCode != http.StatusOK {
		t.Fatalf("receipt status = %d, want 200", r3.StatusCode)
	}

	if got := len(s.Deliveries()); got != 3 {
		t.Fatalf("deliveries = %d, want 3", got)
	}
	if got := len(s.UniqueEffects()); got != 2 {
		t.Fatalf("unique effects = %d, want 2", got)
	}

	s.Reset()
	if len(s.Deliveries()) != 0 || len(s.UniqueEffects()) != 0 {
		t.Fatal("expected empty sink after Reset")
	}
}

func TestSinkConcurrentDuplicates(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_c"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "ord_c:shipment")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("request failed: %v", err)
				return
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()

	if len(s.Deliveries()) != 20 {
		t.Fatalf("deliveries = %d, want 20", len(s.Deliveries()))
	}
	if len(s.UniqueEffects()) != 1 {
		t.Fatalf("unique effects = %d, want 1", len(s.UniqueEffects()))
	}
}

func TestSinkRejectsInvalidRequests(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	tests := []struct {
		name       string
		method     string
		path       string
		key        string
		body       string
		wantStatus int
	}{
		{name: "wrong method", method: http.MethodGet, path: "/effects/shipment", key: "k1", body: "", wantStatus: http.StatusMethodNotAllowed},
		{name: "unknown effect", method: http.MethodPost, path: "/effects/sms", key: "k1", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusNotFound},
		{name: "missing idempotency key", method: http.MethodPost, path: "/effects/shipment", key: "", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusBadRequest},
		{name: "blank idempotency key", method: http.MethodPost, path: "/effects/shipment", key: "   ", body: `{"order_id":"ord_1"}`, wantStatus: http.StatusBadRequest},
		{name: "invalid JSON", method: http.MethodPost, path: "/effects/shipment", key: "k1", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing order_id", method: http.MethodPost, path: "/effects/shipment", key: "k1", body: `{}`, wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, srv.URL+tc.path, bytes.NewBufferString(tc.body))
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestSinkStartAndClose(t *testing.T) {
	s := NewServer()
	if err := s.Start("127.0.0.1:0"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if s.Addr() == "" {
		t.Fatal("expected non-empty bound address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSinkKeyScopingAndOrderConflict(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	post := func(path, key, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post %s: %v", path, err)
		}
		defer resp.Body.Close()
		var payload map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		return resp.StatusCode, payload
	}

	// Same Idempotency-Key across different effect types must not suppress the second effect.
	status, body := post("/effects/shipment", "shared-key", `{"order_id":"ord_1"}`)
	if status != http.StatusOK || body["deduplicated"] != false {
		t.Fatalf("shipment shared-key = %d %v, want 200 deduplicated=false", status, body)
	}
	status, body = post("/effects/receipt_email", "shared-key", `{"order_id":"ord_1"}`)
	if status != http.StatusOK || body["deduplicated"] != false {
		t.Fatalf("receipt_email shared-key = %d %v, want 200 deduplicated=false", status, body)
	}
	if len(s.UniqueEffects()) != 2 {
		t.Fatalf("unique effects after cross-effect reuse = %d, want 2", len(s.UniqueEffects()))
	}

	// Reusing the same (effect, Idempotency-Key) for a different order must return 409 Conflict.
	status, _ = post("/effects/shipment", "shared-key", `{"order_id":"ord_2"}`)
	if status != http.StatusConflict {
		t.Fatalf("cross-order key reuse status = %d, want 409", status)
	}
	if len(s.Deliveries()) != 2 || len(s.UniqueEffects()) != 2 {
		t.Fatalf("conflict must not mutate records: deliveries=%d unique=%d, want 2/2", len(s.Deliveries()), len(s.UniqueEffects()))
	}

	// Original order duplicate still deduplicates normally.
	status, body = post("/effects/shipment", "shared-key", `{"order_id":"ord_1"}`)
	if status != http.StatusOK || body["deduplicated"] != true {
		t.Fatalf("same-order duplicate = %d %v, want 200 deduplicated=true", status, body)
	}
	if len(s.Deliveries()) != 3 || len(s.UniqueEffects()) != 2 {
		t.Fatalf("after valid dup: deliveries=%d unique=%d, want 3/2", len(s.Deliveries()), len(s.UniqueEffects()))
	}
}
