package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeDemoValidation(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(eventsPath, []byte(`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`+"\n"), 0o600); err != nil {
		t.Fatalf("write events: %v", err)
	}
	buggyConfig := filepath.Join(dir, "buggy.yaml")
	buggyYAML := `target: http://127.0.0.1:3001/webhooks/payments
secret_env: DEMO_WEBHOOK_SECRET
reset: http://127.0.0.1:3001/__test__/reset
state: http://127.0.0.1:3001/__test__/state
health: http://127.0.0.1:3001/health
sink: 127.0.0.1:4400
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
`
	if err := os.WriteFile(buggyConfig, []byte(buggyYAML), 0o600); err != nil {
		t.Fatalf("write buggy config: %v", err)
	}
	fixedConfig := filepath.Join(dir, "fixed.yaml")
	fixedYAML := `target: http://127.0.0.1:3002/webhooks/payments
secret_env: DEMO_WEBHOOK_SECRET
reset: http://127.0.0.1:3002/__test__/reset
state: http://127.0.0.1:3002/__test__/state
health: http://127.0.0.1:3002/health
sink: 127.0.0.1:4400
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
`
	if err := os.WriteFile(fixedConfig, []byte(fixedYAML), 0o600); err != nil {
		t.Fatalf("write fixed config: %v", err)
	}
	dupTargetConfig := filepath.Join(dir, "dup-target.yaml")
	dupTargetYAML := `target: http://127.0.0.1:3001/webhooks/payments/
secret_env: DEMO_WEBHOOK_SECRET
reset: http://127.0.0.1:3002/__test__/reset
state: http://127.0.0.1:3002/__test__/state
health: http://127.0.0.1:3002/health
sink: 127.0.0.1:4400
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
`
	if err := os.WriteFile(dupTargetConfig, []byte(dupTargetYAML), 0o600); err != nil {
		t.Fatalf("write dup-target config: %v", err)
	}

	tests := []struct {
		name       string
		args       []string
		secret     string
		wantStderr string
	}{
		{
			name:       "missing buggy-config",
			args:       []string{"serve-demo", "--fixed-config", fixedConfig},
			secret:     "secret",
			wantStderr: "missing required flag --buggy-config",
		},
		{
			name:       "missing fixed-config",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig},
			secret:     "secret",
			wantStderr: "missing required flag --fixed-config",
		},
		{
			name:       "unexpected positional arg",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", fixedConfig, "extra"},
			secret:     "secret",
			wantStderr: "unexpected arguments",
		},
		{
			name:       "non-positive cooldown",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", fixedConfig, "--cooldown", "0s"},
			secret:     "secret",
			wantStderr: "--cooldown must be > 0",
		},
		{
			name:       "missing secret env",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", fixedConfig},
			secret:     "",
			wantStderr: "DEMO_WEBHOOK_SECRET",
		},
		{
			name:       "invalid listen address",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", fixedConfig, "--listen", "bad-addr"},
			secret:     "secret",
			wantStderr: "listen error:",
		},
		{
			name:       "missing buggy config file",
			args:       []string{"serve-demo", "--buggy-config", filepath.Join(dir, "missing.yaml"), "--fixed-config", fixedConfig},
			secret:     "secret",
			wantStderr: "buggy preset error:",
		},
		{
			name:       "identical config files rejected",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", buggyConfig},
			secret:     "secret",
			wantStderr: "must use distinct target URLs",
		},
		{
			name:       "same target URL with trailing slash rejected",
			args:       []string{"serve-demo", "--buggy-config", buggyConfig, "--fixed-config", dupTargetConfig},
			secret:     "secret",
			wantStderr: "must use distinct target URLs",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DEMO_WEBHOOK_SECRET", tc.secret)
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != exitSetup {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", got, exitSetup, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestNormalizeTargetURL(t *testing.T) {
	if got, want := normalizeTargetURL("HTTP://127.0.0.1:3001/webhooks/payments/"), "http://127.0.0.1:3001/webhooks/payments"; got != want {
		t.Fatalf("normalizeTargetURL = %q, want %q", got, want)
	}

	withSlash := normalizeTargetURL("http://127.0.0.1:3001/webhooks/payments?mode=a/")
	withoutSlash := normalizeTargetURL("http://127.0.0.1:3001/webhooks/payments?mode=a")
	if withSlash == withoutSlash {
		t.Fatalf("expected distinct query strings to stay distinct, both normalized to %q", withSlash)
	}
	if !strings.HasSuffix(withSlash, "?mode=a/") {
		t.Fatalf("query string trailing slash was stripped: %q", withSlash)
	}
}
