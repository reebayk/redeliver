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
	"sync"
	"testing"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/shrink"
)

func writeReplayFixture(t *testing.T, storeURL, sinkAddr string) string {
	t.Helper()
	dir := t.TempDir()
	events := strings.Join([]string{
		`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`,
		`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":1800}}`,
		`{"id":"evt_3","type":"payment.refunded","data":{"order_id":"ord_2","amount_cents":1800}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0o600); err != nil {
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

func makeValidArtifact(t *testing.T, eventIDs []string) *shrink.Artifact {
	t.Helper()
	faults := []plan.Fault{
		{ID: "flt_1", Type: plan.FaultDelay, EventID: eventIDs[0], DelayMS: 10},
		{ID: "flt_2", Type: plan.FaultReorder, EventID: eventIDs[1], SwapWith: eventIDs[2]},
	}
	profile := plan.DefaultProfile()
	profile.MinFaults = 1
	profile.MaxFaults = 4
	orig := &plan.Plan{
		Seed:        7,
		MaxAttempts: 5,
		Profile:     profile,
		Events:      eventIDs,
		Faults:      faults,
		Schedule:    plan.BuildSchedule(eventIDs, faults),
	}
	minPlan, err := shrink.BuildCandidate(orig, []plan.Fault{faults[1]})
	if err != nil {
		t.Fatalf("BuildCandidate: %v", err)
	}
	return &shrink.Artifact{
		Version:       shrink.SchemaVersion,
		CreatedAt:     "2027-01-01T16:20:00Z",
		Seed:          7,
		TargetRule:    shrink.TargetRule{Index: 0, Type: config.RuleFinalState},
		Reproduced:    shrink.Reproduction{Hits: 3, Trials: 3},
		Violations:    []rules.Result{{RuleIndex: 0, Type: config.RuleFinalState, Passed: false, Message: "paid != refunded"}},
		OriginalPlan:  orig,
		MinimizedPlan: minPlan,
	}
}

func TestReplayCLI(t *testing.T) {
	const secret = "replay-secret"

	t.Run("reproduces failure and exits 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": map[string]any{"ord_2": map[string]any{"status": "paid"}}})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		artPath := filepath.Join(t.TempDir(), "failure.json")
		if err := shrink.SaveArtifact(artPath, makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_3"})); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitFail {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "replay reproduced failure") || !strings.Contains(stderr.String(), "rule failed") {
			t.Fatalf("unexpected output: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	})

	t.Run("no violation on fixed handler exits 0", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/__test__/state" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": map[string]any{"ord_2": map[string]any{"status": "refunded"}}})
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		artPath := filepath.Join(t.TempDir(), "failure.json")
		if err := shrink.SaveArtifact(artPath, makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_3"})); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "replay ok:") {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("invalid or missing artifact exits 2", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", filepath.Join(t.TempDir(), "missing.json")}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "artifact error:") {
			t.Fatalf("code=%d stderr=%q, want 2 and artifact error", code, stderr.String())
		}
	})

	t.Run("incompatible event IDs exits 2", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		artPath := filepath.Join(t.TempDir(), "mismatch.json")
		if err := shrink.SaveArtifact(artPath, makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_999"})); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "missing from") {
			t.Fatalf("code=%d stderr=%q, want 2 and missing event error", code, stderr.String())
		}
	})

	t.Run("missing target rule index exits 2", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		art := makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_3"})
		art.TargetRule = shrink.TargetRule{Index: 5, Type: config.RuleFinalState}
		art.Violations = []rules.Result{{RuleIndex: 5, Type: config.RuleFinalState, Passed: false, Message: "paid != refunded"}}
		artPath := filepath.Join(t.TempDir(), "oob-rule.json")
		if err := shrink.SaveArtifact(artPath, art); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "out of range") {
			t.Fatalf("code=%d stderr=%q, want 2 and out of range error", code, stderr.String())
		}
	})

	t.Run("mismatched target rule type exits 2", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
		art := makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_3"})
		art.TargetRule = shrink.TargetRule{Index: 0, Type: config.RuleAtMostOnce}
		art.Violations = []rules.Result{{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: false, Message: "shipped twice"}}
		artPath := filepath.Join(t.TempDir(), "type-mismatch.json")
		if err := shrink.SaveArtifact(artPath, art); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitSetup || !strings.Contains(stderr.String(), "does not match config rule type") {
			t.Fatalf("code=%d stderr=%q, want 2 and rule type mismatch error", code, stderr.String())
		}
	})

	t.Run("different rule failing does not claim target reproduced", func(t *testing.T) {
		sinkAddr := pickFreePortAddr(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/webhooks/payments":
				// Emit two keyless shipment effects for ord_1 so rule[1] (at_most_once) fails,
				// while rule[0] (final_state ord_2 == refunded) passes.
				if strings.Contains(r.Header.Get("Content-Type"), "json") {
					body, _ := json.Marshal(map[string]string{"order_id": "ord_1"})
					for i := 0; i < 2; i++ {
						req, _ := http.NewRequest(http.MethodPost, "http://"+sinkAddr+"/effects/shipment", bytes.NewReader(body))
						req.Header.Set("Content-Type", "application/json")
						resp, err := http.DefaultClient.Do(req)
						if err == nil {
							_ = resp.Body.Close()
						}
					}
				}
				_, _ = w.Write([]byte(`{"received":true}`))
			case "/__test__/state":
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": map[string]any{"ord_2": map[string]any{"status": "refunded"}}})
			default:
				_, _ = w.Write([]byte(`{"ok":true}`))
			}
		}))
		defer srv.Close()

		t.Setenv("WEBHOOK_SECRET", secret)
		dir := t.TempDir()
		events := strings.Join([]string{
			`{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":1200}}`,
			`{"id":"evt_2","type":"payment.succeeded","data":{"order_id":"ord_2","amount_cents":1800}}`,
			`{"id":"evt_3","type":"payment.refunded","data":{"order_id":"ord_2","amount_cents":1800}}`,
		}, "\n") + "\n"
		_ = os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0o600)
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
  - {type: at_most_once, effect: shipment, key: order_id}
`, srv.URL, srv.URL, srv.URL, srv.URL, sinkAddr)
		_ = os.WriteFile(cfgPath, []byte(cfg), 0o600)

		artPath := filepath.Join(t.TempDir(), "failure.json")
		if err := shrink.SaveArtifact(artPath, makeValidArtifact(t, []string{"evt_1", "evt_2", "evt_3"})); err != nil {
			t.Fatalf("SaveArtifact: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := run([]string{"replay", "-c", cfgPath, "--file", artPath}, &stdout, &stderr)
		if code != exitFail {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if strings.Contains(stdout.String(), "replay reproduced failure") {
			t.Fatalf("must not claim target failure reproduced: stdout=%q", stdout.String())
		}
		if !strings.Contains(stdout.String(), "replay failed with different rule(s)") {
			t.Fatalf("expected different-rule message, got stdout=%q", stdout.String())
		}
	})
}

func TestRunFailureOutWritesReplayableArtifact(t *testing.T) {
	const secret = "save-secret"
	var (
		mu          sync.Mutex
		orderStatus string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test__/reset":
			mu.Lock()
			orderStatus = "pending"
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/webhooks/payments":
			var ev struct {
				Type string `json:"type"`
				Data struct {
					OrderID string `json:"order_id"`
				} `json:"data"`
			}
			_ = json.NewDecoder(r.Body).Decode(&ev)
			if ev.Data.OrderID == "ord_2" {
				mu.Lock()
				if ev.Type == "payment.succeeded" {
					orderStatus = "paid"
				} else {
					orderStatus = "refunded"
				}
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"received":true}`))
		case "/__test__/state":
			mu.Lock()
			st := orderStatus
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": map[string]any{"ord_2": map[string]any{"status": st}}})
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	t.Setenv("WEBHOOK_SECRET", secret)
	cfgPath := writeReplayFixture(t, srv.URL, pickFreePortAddr(t))
	outPath := filepath.Join(t.TempDir(), "failure.json")

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-c", cfgPath, "--seed", "1", "--runs", "3", "--failure-out", outPath}, &stdout, &stderr)
	if code != exitFail {
		t.Fatalf("run exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}

	art, err := shrink.LoadArtifact(outPath)
	if err != nil {
		t.Fatalf("LoadArtifact failed: %v", err)
	}
	if len(art.MinimizedPlan.Faults) > len(art.OriginalPlan.Faults) {
		t.Fatalf("expected minimized faults <= original faults: %d > %d", len(art.MinimizedPlan.Faults), len(art.OriginalPlan.Faults))
	}

	// Replay the saved failure.json and confirm exit 1.
	stdout.Reset()
	stderr.Reset()
	replayCode := run([]string{"replay", "-c", cfgPath, "--file", outPath}, &stdout, &stderr)
	if replayCode != exitFail {
		t.Fatalf("replay exit code = %d, want 1 (stdout=%q stderr=%q)", replayCode, stdout.String(), stderr.String())
	}
}
