package sink

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSinkArmCrashBeforeEffect(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	var triggered atomic.Int32
	if err := s.ArmCrash(EffectShipment, "ord_1", "before", func() error {
		triggered.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("ArmCrash: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "ord_1:shipment")
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected aborted connection without HTTP reply, got status %d", resp.StatusCode)
	}

	fired, crashErr := s.CrashStatus()
	if !fired || crashErr != nil || triggered.Load() != 1 {
		t.Fatalf("crash status: fired=%v err=%v triggered=%d, want true/nil/1", fired, crashErr, triggered.Load())
	}
	if len(s.Deliveries()) != 0 || len(s.UniqueEffects()) != 0 {
		t.Fatalf("before-crash must not record effect: deliveries=%d unique=%d", len(s.Deliveries()), len(s.UniqueEffects()))
	}

	// One-shot trigger must be disarmed so retry succeeds and records once.
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "ord_1:shipment")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("retry after crash failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("retry status = %d, want 200", resp2.StatusCode)
	}
	if triggered.Load() != 1 || len(s.UniqueEffects()) != 1 {
		t.Fatalf("after retry: triggered=%d unique=%d, want 1/1", triggered.Load(), len(s.UniqueEffects()))
	}
}

func TestSinkArmCrashAfterEffect(t *testing.T) {
	s := NewServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	var triggered atomic.Int32
	if err := s.ArmCrash(EffectShipment, "ord_1", "after", func() error {
		triggered.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("ArmCrash: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "ord_1:shipment")
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected aborted connection without HTTP reply, got status %d", resp.StatusCode)
	}

	fired, crashErr := s.CrashStatus()
	if !fired || crashErr != nil || triggered.Load() != 1 {
		t.Fatalf("crash status: fired=%v err=%v triggered=%d, want true/nil/1", fired, crashErr, triggered.Load())
	}
	if len(s.Deliveries()) != 1 || len(s.UniqueEffects()) != 1 {
		t.Fatalf("after-crash must record effect before abort: deliveries=%d unique=%d", len(s.Deliveries()), len(s.UniqueEffects()))
	}

	// Retry with same Idempotency-Key deduplicates.
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/effects/shipment", bytes.NewBufferString(`{"order_id":"ord_1"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "ord_1:shipment")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("retry after crash failed: %v", err)
	}
	_ = resp2.Body.Close()
	if len(s.Deliveries()) != 2 || len(s.UniqueEffects()) != 1 {
		t.Fatalf("after keyed retry: deliveries=%d unique=%d, want 2/1", len(s.Deliveries()), len(s.UniqueEffects()))
	}
}
