package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunRuleExitCodes(t *testing.T) {
	const testSecret = "cli-rules-secret"

	writeCfg := func(t *testing.T, storeURL, sinkAddr string) string {
		t.Helper()
		dir := t.TempDir()
		eventsPath := filepath.Join(dir, "events.jsonl")
		events := strings.Join([]string{
			`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`,
			`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":1800}}`,
			`{"id":"evt_3","type":"payment.refunded","data":{"order_id":"ord_2","amount_cents":1800}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(eventsPath, []byte(events), 0o600); err != nil {
			t.Fatalf("write events: %v", err)
		}
		cfgPath := filepath.Join(dir, "redeliver.yaml")
		cfg := fmt.Sprintf(`target: %s/webhooks/payments
secret_env: WEBHOOK_SECRET
reset: %s/__test__/reset
state: %s/__test__/state
health: %s/health
sink: %s
crash_service: store
events: events.jsonl
rules:
  - {type: final_state, path: orders.ord_2.status, equals: refunded}
`, storeURL, storeURL, storeURL, storeURL, sinkAddr)
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return cfgPath
	}

	t.Run("passing rule exits 0", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": map[string]any{"ord_2": map[string]any{"status": "refunded"}},
				})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--seed", "1", "--runs", "1"}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "reliability check ok") {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("broken rule exits 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": map[string]any{"ord_2": map[string]any{"status": "paid"}},
				})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--seed", "1", "--runs", "1"}, &stdout, &stderr)
		if code != exitFail {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "rule failed") {
			t.Fatalf("expected rule failure on stderr, got %q", stderr.String())
		}
	})

	t.Run("clean run failing a rule exits 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": map[string]any{"ord_2": map[string]any{"status": "paid"}},
				})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath}, &stdout, &stderr)
		if code != exitFail {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "rule failed") {
			t.Fatalf("expected rule failure on stderr, got %q", stderr.String())
		}
	})

	t.Run("multiple runs reset independently and report failing seed", func(t *testing.T) {
		var resets atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/reset" {
				resets.Add(1)
				_, _ = w.Write([]byte(`{"ok":true}`))
				return
			}
			if r.URL.Path == "/__test__/state" {
				status := "refunded"
				if resets.Load() == 2 {
					status = "paid"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": map[string]any{"ord_2": map[string]any{"status": status}},
				})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--seed", "10", "--runs", "3"}, &stdout, &stderr)
		if code != exitFail {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if got := resets.Load(); got != 3 {
			t.Fatalf("resets = %d, want 3", got)
		}
		if !strings.Contains(stderr.String(), "seed=11") {
			t.Fatalf("expected failing seed=11 in stderr, got %q", stderr.String())
		}
		if !strings.Contains(stdout.String(), "runs=3 failed=1 start_seed=10") {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("explicit --faults=false overrides --seed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": map[string]any{"ord_2": map[string]any{"status": "refunded"}},
				})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--faults=false", "--seed", "5"}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "clean run ok:") {
			t.Fatalf("expected clean run output when --faults=false, got %q", stdout.String())
		}
	})

	t.Run("invalid --runs exits 2", func(t *testing.T) {
		t.Setenv("WEBHOOK_SECRET", testSecret)
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", "unused.yaml", "--runs", "0"}, &stdout, &stderr)
		if code != exitSetup {
			t.Fatalf("exit code = %d, want 2", code)
		}
	})

	t.Run("rejects --compose-file without --crash-effect", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--compose-file", "compose.yml"}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "crash config error:") {
			t.Fatalf("code=%d stderr=%q, want 2 and crash config error", code, stderr.String())
		}
	})

	t.Run("rejects --compose-project without --crash-effect", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", testSecret)
		cfgPath := writeCfg(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", "-c", cfgPath, "--compose-project", "proj"}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "crash config error:") {
			t.Fatalf("code=%d stderr=%q, want 2 and crash config error", code, stderr.String())
		}
	})
}
