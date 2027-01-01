package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reebayk/redeliver/engine/internal/provider"
)

func pickFreePortAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestRun(t *testing.T) {
	const testSecret = "cli-test-secret"
	sinkAddr := pickFreePortAddr(t)

	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/__test__/reset":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/webhooks/payments":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read failed", http.StatusInternalServerError)
				return
			}
			ts := r.Header.Get("X-Timestamp")
			sig := r.Header.Get("X-Signature")
			if sig != provider.Sign(testSecret, ts, raw) {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			var ev struct {
				Type string `json:"type"`
				Data struct {
					OrderID string `json:"order_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if ev.Type == "payment.succeeded" {
				req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/shipment", bytes.NewReader([]byte(fmt.Sprintf(`{"order_id":%q}`, ev.Data.OrderID))))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", ev.Data.OrderID+":shipment")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					http.Error(w, "sink unreachable", http.StatusBadGateway)
					return
				}
				_ = resp.Body.Close()
			}
			_, _ = w.Write([]byte(`{"received":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/__test__/state":
			_, _ = w.Write([]byte(`{"orders":{},"processed_events":[],"outbox":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer store.Close()

	validDir := t.TempDir()
	validEvents := filepath.Join(validDir, "events.jsonl")
	if err := os.WriteFile(validEvents, []byte(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`+"\n"), 0o600); err != nil {
		t.Fatalf("write valid events: %v", err)
	}
	validConfig := filepath.Join(validDir, "redeliver.yaml")
	validYAML := fmt.Sprintf(`target: %s/webhooks/payments
secret_env: WEBHOOK_SECRET
reset: %s/__test__/reset
state: %s/__test__/state
health: %s/health
sink: %s
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
`, store.URL, store.URL, store.URL, store.URL, sinkAddr)
	if err := os.WriteFile(validConfig, []byte(validYAML), 0o600); err != nil {
		t.Fatalf("write valid config: %v", err)
	}

	validExample := filepath.Join("..", "..", "..", "examples", "redeliver.yaml")

	badDir := t.TempDir()
	badConfig := filepath.Join(badDir, "bad.yaml")
	if err := os.WriteFile(badConfig, []byte("target: http://localhost:3000/webhooks/payments\nunknown_field: true\n"), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}

	badEvDir := t.TempDir()
	badEvFile := filepath.Join(badEvDir, "events.jsonl")
	if err := os.WriteFile(badEvFile, []byte(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":-10}}`+"\n"), 0o600); err != nil {
		t.Fatalf("write bad events: %v", err)
	}
	badEvConfig := filepath.Join(badEvDir, "redeliver.yaml")
	badEvYAML := `target: http://localhost:3000/webhooks/payments
secret_env: WEBHOOK_SECRET
reset: http://localhost:3000/__test__/reset
state: http://localhost:3000/__test__/state
health: http://localhost:3000/health
sink: 0.0.0.0:4400
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
`
	if err := os.WriteFile(badEvConfig, []byte(badEvYAML), 0o600); err != nil {
		t.Fatalf("write bad events config: %v", err)
	}

	tests := []struct {
		name       string
		args       []string
		secret     string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "valid clean run",
			args:       []string{"run", "-c", validConfig},
			secret:     testSecret,
			wantCode:   exitOK,
			wantStdout: "clean run ok: events=1 deliveries=1 unique_effects=1",
		},
		{
			name:       "missing secret env var",
			args:       []string{"run", "-c", validExample},
			secret:     "",
			wantCode:   exitSetup,
			wantStderr: "WEBHOOK_SECRET",
		},
		{
			name:       "no arguments",
			args:       nil,
			wantCode:   exitSetup,
			wantStderr: "usage:",
		},
		{
			name:       "unknown command",
			args:       []string{"bogus"},
			wantCode:   exitSetup,
			wantStderr: "unknown command",
		},
		{
			name:       "missing -c flag",
			args:       []string{"run"},
			wantCode:   exitSetup,
			wantStderr: "missing required flag -c",
		},
		{
			name:       "unknown flag",
			args:       []string{"run", "-z"},
			wantCode:   exitSetup,
			wantStderr: "flag provided but not defined",
		},
		{
			name:       "unexpected positional argument",
			args:       []string{"run", "-c", validExample, "extra"},
			wantCode:   exitSetup,
			wantStderr: "unexpected arguments",
		},
		{
			name:       "missing config file",
			args:       []string{"run", "-c", filepath.Join(badDir, "missing.yaml")},
			wantCode:   exitSetup,
			wantStderr: "config error:",
		},
		{
			name:       "invalid config unknown field",
			args:       []string{"run", "-c", badConfig},
			wantCode:   exitSetup,
			wantStderr: "config error:",
		},
		{
			name:       "invalid events file",
			args:       []string{"run", "-c", badEvConfig},
			wantCode:   exitSetup,
			wantStderr: "events error:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WEBHOOK_SECRET", tc.secret)
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", got, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
