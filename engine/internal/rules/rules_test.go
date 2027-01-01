package rules

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

func TestEvaluateAtMostOnce(t *testing.T) {
	rule := []config.Rule{{Type: config.RuleAtMostOnce, Effect: sink.EffectShipment, Key: "order_id"}}
	state := json.RawMessage(`{"orders":{}}`)

	tests := []struct {
		name    string
		effects []sink.Record
		wantOK  bool
		wantMsg string
	}{
		{
			name:    "zero effects passes",
			effects: nil,
			wantOK:  true,
		},
		{
			name: "one shipment per order passes",
			effects: []sink.Record{
				{Effect: sink.EffectShipment, OrderID: "ord_1"},
				{Effect: sink.EffectShipment, OrderID: "ord_2"},
				{Effect: sink.EffectReceiptEmail, OrderID: "ord_1"},
			},
			wantOK: true,
		},
		{
			name: "two shipments for same order fails",
			effects: []sink.Record{
				{Effect: sink.EffectShipment, OrderID: "ord_1"},
				{Effect: sink.EffectShipment, OrderID: "ord_1"},
			},
			wantOK:  false,
			wantMsg: `occurred 2 times for order "ord_1"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Evaluate(rule, tc.effects, state)
			if err != nil {
				t.Fatalf("Evaluate error: %v", err)
			}
			if res[0].Passed != tc.wantOK {
				t.Fatalf("Passed = %v, want %v (msg=%q)", res[0].Passed, tc.wantOK, res[0].Message)
			}
			if tc.wantMsg != "" && !strings.Contains(res[0].Message, tc.wantMsg) {
				t.Fatalf("Message = %q, want substring %q", res[0].Message, tc.wantMsg)
			}
		})
	}
}

func TestEvaluateExactlyOnce(t *testing.T) {
	state := json.RawMessage(`{"orders":{"ord_1":{"status":"paid"},"ord_2":{"status":"refunded"}}}`)

	t.Run("with only list passes when target order occurs once", func(t *testing.T) {
		r := []config.Rule{{Type: config.RuleExactlyOnce, Effect: sink.EffectShipment, Key: "order_id", Only: []string{"ord_1"}}}
		effects := []sink.Record{{Effect: sink.EffectShipment, OrderID: "ord_1"}}
		res, err := Evaluate(r, effects, state)
		if err != nil {
			t.Fatalf("Evaluate error: %v", err)
		}
		if !res[0].Passed {
			t.Fatalf("expected pass, got %+v", res[0])
		}
	})

	t.Run("with only list fails when target order missing", func(t *testing.T) {
		r := []config.Rule{{Type: config.RuleExactlyOnce, Effect: sink.EffectShipment, Key: "order_id", Only: []string{"ord_1"}}}
		res, err := Evaluate(r, nil, state)
		if err != nil {
			t.Fatalf("Evaluate error: %v", err)
		}
		if res[0].Passed || !strings.Contains(res[0].Message, "occurred 0 times") {
			t.Fatalf("expected 0 times failure, got %+v", res[0])
		}
	})

	t.Run("with only list fails when target order duplicated", func(t *testing.T) {
		r := []config.Rule{{Type: config.RuleExactlyOnce, Effect: sink.EffectShipment, Key: "order_id", Only: []string{"ord_1"}}}
		effects := []sink.Record{
			{Effect: sink.EffectShipment, OrderID: "ord_1"},
			{Effect: sink.EffectShipment, OrderID: "ord_1"},
		}
		res, err := Evaluate(r, effects, state)
		if err != nil {
			t.Fatalf("Evaluate error: %v", err)
		}
		if res[0].Passed || !strings.Contains(res[0].Message, "occurred 2 times") {
			t.Fatalf("expected 2 times failure, got %+v", res[0])
		}
	})

	t.Run("without only list checks all known orders", func(t *testing.T) {
		r := []config.Rule{{Type: config.RuleExactlyOnce, Effect: sink.EffectShipment, Key: "order_id"}}
		effects := []sink.Record{{Effect: sink.EffectShipment, OrderID: "ord_1"}}
		res, err := Evaluate(r, effects, state)
		if err != nil {
			t.Fatalf("Evaluate error: %v", err)
		}
		if res[0].Passed || !strings.Contains(res[0].Message, `"ord_2"`) {
			t.Fatalf("expected failure for missing ord_2, got %+v", res[0])
		}
	})

	t.Run("without only list fails when no orders exist", func(t *testing.T) {
		r := []config.Rule{{Type: config.RuleExactlyOnce, Effect: sink.EffectShipment, Key: "order_id"}}
		res, err := Evaluate(r, nil, json.RawMessage(`{"orders":{}}`))
		if err != nil {
			t.Fatalf("Evaluate error: %v", err)
		}
		if res[0].Passed {
			t.Fatalf("expected failure when no orders exist, got %+v", res[0])
		}
	})
}

func TestEvaluateFinalState(t *testing.T) {
	state := json.RawMessage(`{"orders":{"ord_1":{"status":"paid","total_cents":1200,"big_id":9007199254740993},"ord_2":{"status":"refunded"}}}`)

	tests := []struct {
		name   string
		path   string
		equals any
		wantOK bool
	}{
		{name: "matching string", path: "orders.ord_2.status", equals: "refunded", wantOK: true},
		{name: "mismatched string", path: "orders.ord_2.status", equals: "paid", wantOK: false},
		{name: "matching integer", path: "orders.ord_1.total_cents", equals: 1200, wantOK: true},
		{name: "matching large int64 beyond float64 precision", path: "orders.ord_1.big_id", equals: int64(9007199254740993), wantOK: true},
		{name: "mismatched adjacent large int64", path: "orders.ord_1.big_id", equals: int64(9007199254740992), wantOK: false},
		{name: "missing path", path: "orders.ord_99.status", equals: "paid", wantOK: false},
		{name: "non-object intermediate", path: "orders.ord_1.status.extra", equals: "x", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := []config.Rule{{Type: config.RuleFinalState, Path: tc.path, Equals: tc.equals}}
			res, err := Evaluate(r, nil, state)
			if err != nil {
				t.Fatalf("Evaluate error: %v", err)
			}
			if res[0].Passed != tc.wantOK {
				t.Fatalf("Passed = %v, want %v (msg=%q)", res[0].Passed, tc.wantOK, res[0].Message)
			}
		})
	}
}

func TestEvaluateErrorsAndHelpers(t *testing.T) {
	if _, err := Evaluate(nil, nil, nil); err == nil {
		t.Fatal("expected error for empty rules")
	}
	if _, err := Evaluate([]config.Rule{{Type: config.RuleAtMostOnce, Effect: "shipment", Key: "bad"}}, nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for unsupported key")
	}
	if _, err := Evaluate([]config.Rule{{Type: config.RuleAtMostOnce, Effect: "shipment", Key: "order_id"}}, nil, json.RawMessage(`{bad`)); err == nil {
		t.Fatal("expected error for invalid JSON state")
	}
	if _, err := Evaluate([]config.Rule{{Type: "bogus"}}, nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for unknown rule type")
	}

	results := []Result{
		{RuleIndex: 0, Passed: true},
		{RuleIndex: 1, Passed: false},
	}
	if AllPassed(results) {
		t.Fatal("expected AllPassed=false")
	}
	if len(Failed(results)) != 1 || Failed(results)[0].RuleIndex != 1 {
		t.Fatalf("unexpected Failed(): %+v", Failed(results))
	}
}
