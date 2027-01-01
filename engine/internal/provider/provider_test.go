package provider

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignMatchesContract(t *testing.T) {
	secret := "test-secret"
	ts := "1700000000"
	body := []byte(`{"id":"evt_1", "type":"payment.succeeded", "data":{"order_id":"ord_1","amount_cents":1200}}`)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + string(body)))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	got := Sign(secret, ts, body)
	if got != want {
		t.Fatalf("Sign() = %q, want %q", got, want)
	}
}

func TestSendSuccessPreservesRawBytesAndHeaders(t *testing.T) {
	raw := []byte(`{"id":"evt_1",  "type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`)
	secret := "whsec_123"
	fixedNow := time.Unix(1700000123, 456789000).UTC()

	var gotBody []byte
	var gotTS, gotSig, gotCT string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		gotTS = r.Header.Get("X-Timestamp")
		gotSig = r.Header.Get("X-Signature")
		gotCT = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &Client{
		Target: srv.URL,
		Secret: secret,
		Now:    func() time.Time { return fixedNow },
	}

	res, err := client.Send(context.Background(), raw)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if res.StatusCode != http.StatusOK || len(res.Attempts) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if string(gotBody) != string(raw) {
		t.Fatalf("body modified:\n got: %s\nwant: %s", gotBody, raw)
	}
	if gotCT != "application/json" {
		t.Fatalf("content-type = %q, want application/json", gotCT)
	}
	if gotTS != "1700000123" {
		t.Fatalf("X-Timestamp = %q, want 1700000123", gotTS)
	}
	if wantSig := Sign(secret, gotTS, raw); gotSig != wantSig {
		t.Fatalf("X-Signature = %q, want %q", gotSig, wantSig)
	}
	if !res.Attempts[0].SentAt.Equal(fixedNow) {
		t.Fatalf("Attempts[0].SentAt = %v, want %v", res.Attempts[0].SentAt, fixedNow)
	}
	if res.Attempts[0].SentAt.Location() != time.UTC {
		t.Fatalf("Attempts[0].SentAt location = %v, want UTC", res.Attempts[0].SentAt.Location())
	}
}

func TestSendRetriesWithExponentialBackoffAndResigns(t *testing.T) {
	var calls atomic.Int32
	var timestamps []string
	var signatures []string
	var sleeps []time.Duration

	raw := []byte(`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":500}}`)
	secret := "retry-secret"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		timestamps = append(timestamps, r.Header.Get("X-Timestamp"))
		signatures = append(signatures, r.Header.Get("X-Signature"))
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var tick atomic.Int64
	tick.Store(1700000000)

	client := &Client{
		Target:      srv.URL,
		Secret:      secret,
		MaxAttempts: 5,
		BaseBackoff: 50 * time.Millisecond,
		Now: func() time.Time {
			return time.Unix(tick.Add(1), 0).UTC()
		},
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}

	res, err := client.Send(context.Background(), raw)
	if err != nil {
		t.Fatalf("expected eventual success, got error: %v", err)
	}
	if len(res.Attempts) != 3 {
		t.Fatalf("attempts = %d, want 3", len(res.Attempts))
	}
	if len(sleeps) != 2 || sleeps[0] != 50*time.Millisecond || sleeps[1] != 100*time.Millisecond {
		t.Fatalf("backoffs = %v, want [50ms 100ms]", sleeps)
	}
	if timestamps[0] == timestamps[1] || timestamps[1] == timestamps[2] {
		t.Fatalf("expected fresh timestamp on each attempt, got %v", timestamps)
	}
	for i := range timestamps {
		if want := Sign(secret, timestamps[i], raw); signatures[i] != want {
			t.Fatalf("attempt %d signature mismatch: got %q want %q", i+1, signatures[i], want)
		}
	}
}

func TestSendExhaustsMaxAttemptsWithBackoff(t *testing.T) {
	var sleeps []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := &Client{
		Target:      srv.URL,
		Secret:      "s",
		MaxAttempts: 5,
		BaseBackoff: 50 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}

	res, err := client.Send(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("expected error after exhausting retries, got nil")
	}
	if len(res.Attempts) != 5 {
		t.Fatalf("attempts = %d, want 5", len(res.Attempts))
	}
	wantSleeps := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}
	for i, want := range wantSleeps {
		if i >= len(sleeps) || sleeps[i] != want {
			t.Fatalf("backoffs = %v, want %v", sleeps, wantSleeps)
		}
	}
}

func TestSendDoesNotRetryClientErrorsExcept429(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		client := &Client{
			Target: srv.URL,
			Secret: "s",
			Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
		}
		res, err := client.Send(context.Background(), []byte(`{}`))
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: expected error, got nil", code)
		}
		if len(res.Attempts) != 1 {
			t.Fatalf("status %d: attempts = %d, want 1", code, len(res.Attempts))
		}
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &Client{
		Target: srv.URL,
		Secret: "s",
		Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
	}
	res, err := client.Send(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatalf("429 retry should succeed, got: %v", err)
	}
	if len(res.Attempts) != 2 {
		t.Fatalf("429 attempts = %d, want 2", len(res.Attempts))
	}
}

func TestSendHandlesNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	target := srv.URL
	srv.Close()

	client := &Client{
		Target:      target,
		Secret:      "s",
		MaxAttempts: 2,
		BaseBackoff: time.Millisecond,
		Sleep:       func(_ context.Context, _ time.Duration) error { return nil },
	}

	res, err := client.Send(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("expected network error, got nil")
	}
	if len(res.Attempts) != 2 || res.Attempts[0].Err == "" {
		t.Fatalf("expected 2 recorded network-error attempts, got %+v", res.Attempts)
	}
}
