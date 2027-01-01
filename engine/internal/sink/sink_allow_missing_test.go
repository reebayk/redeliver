package sink

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSinkAllowMissingKeyRecordsWithoutDedup(t *testing.T) {
	s := NewServer()
	s.AllowMissingKey = true
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	post := func(key string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode
	}

	// Keyless requests (like buggy mode) must both be counted as unique effects.
	if st := post(""); st != http.StatusOK {
		t.Fatalf("first keyless status = %d, want 200", st)
	}
	if st := post(""); st != http.StatusOK {
		t.Fatalf("second keyless status = %d, want 200", st)
	}
	if len(s.Deliveries()) != 2 || len(s.UniqueEffects()) != 2 {
		t.Fatalf("keyless counts: deliveries=%d unique=%d, want 2/2", len(s.Deliveries()), len(s.UniqueEffects()))
	}

	// Keyed requests must still deduplicate normally.
	if st := post("ord_1:shipment"); st != http.StatusOK {
		t.Fatalf("first keyed status = %d, want 200", st)
	}
	if st := post("ord_1:shipment"); st != http.StatusOK {
		t.Fatalf("second keyed status = %d, want 200", st)
	}
	if len(s.Deliveries()) != 4 || len(s.UniqueEffects()) != 3 {
		t.Fatalf("mixed counts: deliveries=%d unique=%d, want 4/3", len(s.Deliveries()), len(s.UniqueEffects()))
	}
}
