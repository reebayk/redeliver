package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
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
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "valid example config",
			args:       []string{"run", "-c", validExample},
			wantCode:   exitOK,
			wantStdout: "config ok:",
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
