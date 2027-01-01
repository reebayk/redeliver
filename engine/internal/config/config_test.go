package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validConfigYAML = `target: http://localhost:3000/webhooks/payments
secret_env: WEBHOOK_SECRET
reset: http://localhost:3000/__test__/reset
state: http://localhost:3000/__test__/state
health: http://localhost:3000/health
sink: 0.0.0.0:4400
crash_service: store
events: events.jsonl
rules:
  - {type: at_most_once, effect: shipment, key: order_id}
  - {type: exactly_once, effect: shipment, key: order_id, only: [ord_1]}
  - {type: final_state, path: orders.ord_2.status, equals: refunded}
`

func writeTempFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp file %s: %v", p, err)
	}
	return p
}

func TestLoadConfigValid(t *testing.T) {
	dir := t.TempDir()
	cfgPath := writeTempFile(t, dir, "redeliver.yaml", validConfigYAML)

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("expected valid config, got error: %v", err)
	}

	wantEvents := filepath.Join(dir, "events.jsonl")
	if cfg.Events != wantEvents {
		t.Fatalf("events path = %q, want %q", cfg.Events, wantEvents)
	}
	if cfg.SecretEnv != "WEBHOOK_SECRET" {
		t.Fatalf("secret_env = %q, want WEBHOOK_SECRET", cfg.SecretEnv)
	}
	if len(cfg.Rules) != 3 {
		t.Fatalf("len(rules) = %d, want 3", len(cfg.Rules))
	}
	if cfg.Rules[1].Only[0] != "ord_1" {
		t.Fatalf("rules[1].only = %v, want [ord_1]", cfg.Rules[1].Only)
	}
	if cfg.Rules[2].Equals != "refunded" {
		t.Fatalf("rules[2].equals = %v, want refunded", cfg.Rules[2].Equals)
	}
}

func TestLoadConfigValidVariants(t *testing.T) {
	absEvents := filepath.Join(t.TempDir(), "custom-events.jsonl")
	tests := []struct {
		name    string
		content string
		check   func(t *testing.T, cfg *Config)
	}{
		{
			name:    "IPv6 sink",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", `"[::1]:4400"`, 1),
			check: func(t *testing.T, cfg *Config) {
				if cfg.Sink != "[::1]:4400" {
					t.Fatalf("sink = %q, want [::1]:4400", cfg.Sink)
				}
			},
		},
		{
			name:    "hostname sink",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", "localhost:4400", 1),
			check: func(t *testing.T, cfg *Config) {
				if cfg.Sink != "localhost:4400" {
					t.Fatalf("sink = %q, want localhost:4400", cfg.Sink)
				}
			},
		},
		{
			name:    "leading underscore secret_env",
			content: strings.Replace(validConfigYAML, "WEBHOOK_SECRET", "_SECRET_2", 1),
			check: func(t *testing.T, cfg *Config) {
				if cfg.SecretEnv != "_SECRET_2" {
					t.Fatalf("secret_env = %q, want _SECRET_2", cfg.SecretEnv)
				}
			},
		},
		{
			name:    "absolute events path preserved",
			content: strings.Replace(validConfigYAML, "events: events.jsonl", "events: "+absEvents, 1),
			check: func(t *testing.T, cfg *Config) {
				if cfg.Events != filepath.Clean(absEvents) {
					t.Fatalf("events = %q, want %q", cfg.Events, filepath.Clean(absEvents))
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, t.TempDir(), "redeliver.yaml", tc.content)
			cfg, err := LoadConfig(p)
			if err != nil {
				t.Fatalf("expected valid config, got error: %v", err)
			}
			tc.check(t, cfg)
		})
	}
}

func TestLoadConfigErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "empty file",
			content: "",
			wantErr: "empty",
		},
		{
			name:    "malformed YAML",
			content: "target: [unclosed\n",
			wantErr: "parse config",
		},
		{
			name:    "unknown field",
			content: validConfigYAML + "extra_field: oops\n",
			wantErr: "extra_field",
		},
		{
			name:    "missing target",
			content: strings.Replace(validConfigYAML, "target: http://localhost:3000/webhooks/payments\n", "", 1),
			wantErr: `field "target" is required`,
		},
		{
			name:    "invalid URL scheme",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/health", "ftp://localhost:3000/health", 1),
			wantErr: "http or https",
		},
		{
			name:    "URL missing host",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/__test__/reset", "http:///reset", 1),
			wantErr: "must include a host",
		},
		{
			name:    "invalid secret_env name",
			content: strings.Replace(validConfigYAML, "WEBHOOK_SECRET", "123-BAD", 1),
			wantErr: "environment variable name",
		},
		{
			name:    "invalid sink format",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", "not-a-host-port", 1),
			wantErr: "host:port",
		},
		{
			name:    "invalid sink port out of range",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", "0.0.0.0:70000", 1),
			wantErr: "invalid port",
		},
		{
			name:    "missing sink host",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", ":4400", 1),
			wantErr: "must include a host",
		},
		{
			name:    "missing crash_service",
			content: strings.Replace(validConfigYAML, "crash_service: store\n", "", 1),
			wantErr: `field "crash_service" is required`,
		},
		{
			name:    "missing events",
			content: strings.Replace(validConfigYAML, "events: events.jsonl\n", "", 1),
			wantErr: `field "events" is required`,
		},
		{
			name:    "missing rules",
			content: strings.Split(validConfigYAML, "rules:")[0],
			wantErr: "at least one rule",
		},
		{
			name:    "unknown rule type",
			content: strings.Replace(validConfigYAML, "at_most_once", "sometimes", 1),
			wantErr: "unknown rule type",
		},
		{
			name:    "at_most_once missing effect",
			content: strings.Replace(validConfigYAML, "{type: at_most_once, effect: shipment, key: order_id}", "{type: at_most_once, key: order_id}", 1),
			wantErr: `field "effect" is required`,
		},
		{
			name:    "exactly_once empty only entry",
			content: strings.Replace(validConfigYAML, "only: [ord_1]", `only: [""]`, 1),
			wantErr: "only[0] must be non-empty",
		},
		{
			name:    "final_state missing equals",
			content: strings.Replace(validConfigYAML, "{type: final_state, path: orders.ord_2.status, equals: refunded}", "{type: final_state, path: orders.ord_2.status}", 1),
			wantErr: `field "equals" is required`,
		},
		{
			name:    "final_state disallowed effect",
			content: strings.Replace(validConfigYAML, "{type: final_state, path: orders.ord_2.status, equals: refunded}", "{type: final_state, path: orders.ord_2.status, equals: refunded, effect: shipment}", 1),
			wantErr: "only fields path and equals",
		},
		{
			name:    "final_state explicit empty only",
			content: strings.Replace(validConfigYAML, "{type: final_state, path: orders.ord_2.status, equals: refunded}", "{type: final_state, path: orders.ord_2.status, equals: refunded, only: []}", 1),
			wantErr: "only fields path and equals",
		},
		{
			name:    "at_most_once explicit empty only",
			content: strings.Replace(validConfigYAML, "{type: at_most_once, effect: shipment, key: order_id}", "{type: at_most_once, effect: shipment, key: order_id, only: []}", 1),
			wantErr: "only fields effect and key",
		},
		{
			name:    "at_most_once disallowed only",
			content: strings.Replace(validConfigYAML, "{type: at_most_once, effect: shipment, key: order_id}", "{type: at_most_once, effect: shipment, key: order_id, only: [ord_1]}", 1),
			wantErr: "only fields effect and key",
		},
		{
			name:    "at_most_once disallowed path",
			content: strings.Replace(validConfigYAML, "{type: at_most_once, effect: shipment, key: order_id}", "{type: at_most_once, effect: shipment, key: order_id, path: orders.ord_1.status}", 1),
			wantErr: "only fields effect and key",
		},
		{
			name:    "at_most_once disallowed equals",
			content: strings.Replace(validConfigYAML, "{type: at_most_once, effect: shipment, key: order_id}", "{type: at_most_once, effect: shipment, key: order_id, equals: paid}", 1),
			wantErr: "only fields effect and key",
		},
		{
			name:    "exactly_once disallowed path",
			content: strings.Replace(validConfigYAML, "{type: exactly_once, effect: shipment, key: order_id, only: [ord_1]}", "{type: exactly_once, effect: shipment, key: order_id, only: [ord_1], path: orders.ord_1.status}", 1),
			wantErr: "path and equals are not allowed",
		},
		{
			name:    "exactly_once disallowed equals",
			content: strings.Replace(validConfigYAML, "{type: exactly_once, effect: shipment, key: order_id, only: [ord_1]}", "{type: exactly_once, effect: shipment, key: order_id, only: [ord_1], equals: paid}", 1),
			wantErr: "path and equals are not allowed",
		},
		{
			name:    "URL missing hostname with port",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/health", "http://:3000/health", 1),
			wantErr: "must include a host",
		},
		{
			name:    "URL port out of range",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/health", "http://localhost:99999/health", 1),
			wantErr: "invalid port",
		},
		{
			name:    "URL non-numeric port",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/health", "http://localhost:abc/health", 1),
			wantErr: "invalid port",
		},
		{
			name:    "URL empty port after colon",
			content: strings.Replace(validConfigYAML, "http://localhost:3000/health", "http://localhost:/health", 1),
			wantErr: "empty port",
		},
		{
			name:    "sink signed port rejected",
			content: strings.Replace(validConfigYAML, "0.0.0.0:4400", "0.0.0.0:+4400", 1),
			wantErr: "invalid port",
		},
		{
			name:    "invalid secret_env character",
			content: strings.Replace(validConfigYAML, "WEBHOOK_SECRET", "WEBHOOK$SECRET", 1),
			wantErr: "environment variable name",
		},
		{
			name:    "second YAML document rejected",
			content: validConfigYAML + "---\ntarget: http://localhost:3000/webhooks/payments\n",
			wantErr: "second YAML document",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, t.TempDir(), "redeliver.yaml", tc.content)
			_, err := LoadConfig(p)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestLoadEventsValidAndPreservesOrderAndRawBytes(t *testing.T) {
	dir := t.TempDir()
	line1 := `{"id":"evt_1", "type":"payment.succeeded", "data":{"order_id":"ord_1","amount_cents":1200}}`
	line2 := `{"id":"evt_2","type":"payment.refunded","data":{"order_id":"ord_1","amount_cents":1200}}`
	content := "\n" + line1 + "\r\n\n" + line2 + "\n"
	p := writeTempFile(t, dir, "events.jsonl", content)

	events, err := LoadEvents(p)
	if err != nil {
		t.Fatalf("expected valid events, got error: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, want 2", len(events))
	}
	if events[0].ID != "evt_1" || events[1].ID != "evt_2" {
		t.Fatalf("order mismatch: got [%s, %s]", events[0].ID, events[1].ID)
	}
	if string(events[0].Raw) != line1 {
		t.Fatalf("raw bytes not preserved:\n got: %s\nwant: %s", string(events[0].Raw), line1)
	}
	if events[0].Data.AmountCents != 1200 {
		t.Fatalf("amount_cents = %d, want 1200", events[0].Data.AmountCents)
	}
}

func TestLoadEventsErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "empty file",
			content: "\n  \n",
			wantErr: "no events",
		},
		{
			name:    "malformed JSONL",
			content: `{"id":"evt_1",`,
			wantErr: "invalid JSON",
		},
		{
			name:    "trailing JSON value",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":100}} {}`,
			wantErr: "trailing JSON",
		},
		{
			name:    "missing id",
			content: `{"type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":100}}`,
			wantErr: `field "id" is required`,
		},
		{
			name:    "unknown event type",
			content: `{"id":"evt_1","type":"payment.pending","data":{"order_id":"ord_1","amount_cents":100}}`,
			wantErr: "unknown event type",
		},
		{
			name:    "missing data",
			content: `{"id":"evt_1","type":"payment.succeeded"}`,
			wantErr: `field "data" is required`,
		},
		{
			name:    "missing order_id",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"amount_cents":100}}`,
			wantErr: `field "data.order_id" is required`,
		},
		{
			name:    "missing amount_cents",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1"}}`,
			wantErr: `field "data.amount_cents" is required`,
		},
		{
			name:    "zero amount_cents",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":0}}`,
			wantErr: "must be positive",
		},
		{
			name:    "negative amount_cents",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":-50}}`,
			wantErr: "must be positive",
		},
		{
			name:    "fractional amount_cents",
			content: `{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":12.5}}`,
			wantErr: "invalid JSON",
		},
		{
			name: "duplicate event id",
			content: strings.Join([]string{
				`{"id":"evt_dup","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":100}}`,
				`{"id":"evt_dup","type":"payment.refunded","data":{"order_id":"ord_1","amount_cents":100}}`,
			}, "\n"),
			wantErr: "duplicate event id",
		},
		{
			name:    "unknown field",
			content: `{"id":"evt_1","type":"payment.succeeded","extra":true,"data":{"order_id":"ord_1","amount_cents":100}}`,
			wantErr: "unknown field",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, t.TempDir(), "events.jsonl", tc.content)
			_, err := LoadEvents(p)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestLoadEventsMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist.jsonl")
	_, err := LoadEvents(missing)
	if err == nil {
		t.Fatal("expected error for missing events file, got nil")
	}
	if !strings.Contains(err.Error(), "read events") {
		t.Fatalf("error = %q, want substring %q", err.Error(), "read events")
	}
}

func TestLoadExamples(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "..", "examples", "redeliver.yaml")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", cfgPath, err)
	}
	events, err := LoadEvents(cfg.Events)
	if err != nil {
		t.Fatalf("LoadEvents(%s): %v", cfg.Events, err)
	}
	if len(events) != 3 {
		t.Fatalf("len(events) = %d, want 3", len(events))
	}
	if len(cfg.Rules) != 4 {
		t.Fatalf("len(rules) = %d, want 4", len(cfg.Rules))
	}
}
