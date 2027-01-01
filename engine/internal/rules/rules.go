package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

// Result captures the evaluation outcome for one configured reliability rule.
type Result struct {
	RuleIndex int    `json:"rule_index"`
	Type      string `json:"type"`
	Passed    bool   `json:"passed"`
	Message   string `json:"message"`
}

// Evaluate checks all configured rules against deduplicated sink effects and final store state JSON.
// Configuration/schema errors (such as unsupported keys or invalid JSON state) are returned as errors;
// broken reliability guarantees are returned as Result entries with Passed=false.
func Evaluate(rules []config.Rule, uniqueEffects []sink.Record, stateJSON json.RawMessage) ([]Result, error) {
	if len(rules) == 0 {
		return nil, fmt.Errorf("rules list is empty")
	}

	var state any
	if len(bytes.TrimSpace(stateJSON)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(stateJSON))
		dec.UseNumber()
		if err := dec.Decode(&state); err != nil {
			return nil, fmt.Errorf("parse state JSON: %w", err)
		}
	}

	results := make([]Result, 0, len(rules))
	for i, r := range rules {
		res, err := evalRule(i, r, uniqueEffects, state)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return results, nil
}

// AllPassed returns true when every rule result passed.
func AllPassed(results []Result) bool {
	for _, r := range results {
		if !r.Passed {
			return false
		}
	}
	return len(results) > 0
}

// Failed returns only rule results that did not pass.
func Failed(results []Result) []Result {
	var out []Result
	for _, r := range results {
		if !r.Passed {
			out = append(out, r)
		}
	}
	return out
}

func evalRule(idx int, r config.Rule, uniqueEffects []sink.Record, state any) (Result, error) {
	switch r.Type {
	case config.RuleAtMostOnce:
		if r.Key != "order_id" {
			return Result{}, fmt.Errorf("rules[%d] (%s): unsupported key %q (only \"order_id\" is supported)", idx, r.Type, r.Key)
		}
		counts := countEffectsByOrder(uniqueEffects, r.Effect)
		for _, orderID := range sortedKeys(counts) {
			if counts[orderID] > 1 {
				return Result{
					RuleIndex: idx,
					Type:      r.Type,
					Passed:    false,
					Message:   fmt.Sprintf("effect %q occurred %d times for order %q (expected at most 1)", r.Effect, counts[orderID], orderID),
				}, nil
			}
		}
		return Result{
			RuleIndex: idx,
			Type:      r.Type,
			Passed:    true,
			Message:   fmt.Sprintf("effect %q occurred at most once per %s", r.Effect, r.Key),
		}, nil

	case config.RuleExactlyOnce:
		if r.Key != "order_id" {
			return Result{}, fmt.Errorf("rules[%d] (%s): unsupported key %q (only \"order_id\" is supported)", idx, r.Type, r.Key)
		}
		counts := countEffectsByOrder(uniqueEffects, r.Effect)
		targets := r.Only
		if len(targets) == 0 {
			targets = collectOrderIDs(uniqueEffects, state)
		}
		if len(targets) == 0 {
			return Result{
				RuleIndex: idx,
				Type:      r.Type,
				Passed:    false,
				Message:   fmt.Sprintf("no orders available to verify exactly_once for effect %q", r.Effect),
			}, nil
		}
		for _, orderID := range targets {
			if counts[orderID] != 1 {
				return Result{
					RuleIndex: idx,
					Type:      r.Type,
					Passed:    false,
					Message:   fmt.Sprintf("effect %q occurred %d times for order %q (expected exactly 1)", r.Effect, counts[orderID], orderID),
				}, nil
			}
		}
		return Result{
			RuleIndex: idx,
			Type:      r.Type,
			Passed:    true,
			Message:   fmt.Sprintf("effect %q occurred exactly once for %v", r.Effect, targets),
		}, nil

	case config.RuleFinalState:
		if strings.TrimSpace(r.Path) == "" {
			return Result{}, fmt.Errorf("rules[%d] (%s): path is empty", idx, r.Type)
		}
		got, ok := lookupPath(state, r.Path)
		if !ok {
			return Result{
				RuleIndex: idx,
				Type:      r.Type,
				Passed:    false,
				Message:   fmt.Sprintf("state path %q not found", r.Path),
			}, nil
		}
		equal, err := valuesEqual(got, r.Equals)
		if err != nil {
			return Result{}, fmt.Errorf("rules[%d] (%s): compare %q: %w", idx, r.Type, r.Path, err)
		}
		if !equal {
			return Result{
				RuleIndex: idx,
				Type:      r.Type,
				Passed:    false,
				Message:   fmt.Sprintf("state %q = %v, want %v", r.Path, got, r.Equals),
			}, nil
		}
		return Result{
			RuleIndex: idx,
			Type:      r.Type,
			Passed:    true,
			Message:   fmt.Sprintf("state %q == %v", r.Path, r.Equals),
		}, nil

	default:
		return Result{}, fmt.Errorf("rules[%d]: unknown rule type %q", idx, r.Type)
	}
}

func countEffectsByOrder(effects []sink.Record, effectType string) map[string]int {
	counts := make(map[string]int)
	for _, rec := range effects {
		if rec.Effect == effectType {
			counts[rec.OrderID]++
		}
	}
	return counts
}

func collectOrderIDs(effects []sink.Record, state any) []string {
	set := make(map[string]struct{})
	for _, rec := range effects {
		if rec.OrderID != "" {
			set[rec.OrderID] = struct{}{}
		}
	}
	if root, ok := state.(map[string]any); ok {
		if orders, ok := root["orders"].(map[string]any); ok {
			for id := range orders {
				set[id] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func lookupPath(root any, path string) (any, bool) {
	curr := root
	for _, seg := range strings.Split(path, ".") {
		obj, ok := curr.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := obj[seg]
		if !exists {
			return nil, false
		}
		curr = next
	}
	return curr, true
}

func valuesEqual(got, want any) (bool, error) {
	gb, err := json.Marshal(got)
	if err != nil {
		return false, fmt.Errorf("marshal actual value: %w", err)
	}
	wb, err := json.Marshal(want)
	if err != nil {
		return false, fmt.Errorf("marshal expected value: %w", err)
	}
	return bytes.Equal(gb, wb), nil
}
