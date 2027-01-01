package shrink

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
)

func makeNoisyPlan(t *testing.T) *plan.Plan {
	t.Helper()
	faults := []plan.Fault{
		{ID: "flt_1", Type: plan.FaultDelay, EventID: "evt_1", DelayMS: 20},
		{ID: "flt_2", Type: plan.FaultDropRequest, EventID: "evt_1", Attempt: 1},
		{ID: "flt_3", Type: plan.FaultReorder, EventID: "evt_2", SwapWith: "evt_3"},
		{ID: "flt_4", Type: plan.FaultDelay, EventID: "evt_3", DelayMS: 10},
		{ID: "flt_5", Type: plan.FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: false},
		{ID: "flt_6", Type: plan.FaultDropResponse, EventID: "evt_2", Attempt: 1},
	}
	profile := plan.DefaultProfile()
	profile.MinFaults = 4
	profile.MaxFaults = 6
	p := &plan.Plan{
		Seed:        42,
		MaxAttempts: 5,
		Profile:     profile,
		Events:      []string{"evt_1", "evt_2", "evt_3"},
		Faults:      faults,
		Schedule:    plan.BuildSchedule([]string{"evt_1", "evt_2", "evt_3"}, faults),
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("noisy plan invalid: %v", err)
	}
	return p
}

func hasFaultID(p *plan.Plan, id string) bool {
	for _, f := range p.Faults {
		if f.ID == id {
			return true
		}
	}
	return false
}

func TestDDMinShrinksToSingleFaultAndVerifiesOneMinimality(t *testing.T) {
	orig := makeNoisyPlan(t)
	target := TargetRule{Index: 3, Type: config.RuleFinalState}

	testFn := func(_ context.Context, cand *plan.Plan) ([]rules.Result, error) {
		if hasFaultID(cand, "flt_3") {
			return []rules.Result{
				{RuleIndex: 3, Type: config.RuleFinalState, Passed: false, Message: "ord_2 is paid, want refunded"},
			}, nil
		}
		return []rules.Result{
			{RuleIndex: 3, Type: config.RuleFinalState, Passed: true, Message: "ok"},
		}, nil
	}

	art, err := DDMin(context.Background(), orig, target, nil, testFn, 3)
	if err != nil {
		t.Fatalf("DDMin failed: %v", err)
	}
	if len(art.MinimizedPlan.Faults) != 1 || art.MinimizedPlan.Faults[0].ID != "flt_3" {
		t.Fatalf("minimized faults = %+v, want only [flt_3]", art.MinimizedPlan.Faults)
	}
	if art.Reproduced.Hits != 3 || art.Reproduced.Trials != 3 {
		t.Fatalf("reproduced = %+v, want 3/3", art.Reproduced)
	}

	// Verify 1-minimality directly: removing flt_3 stops reproducing.
	emptyCand, err := BuildCandidate(orig, nil)
	if err != nil {
		t.Fatalf("BuildCandidate empty: %v", err)
	}
	res, _ := testFn(context.Background(), emptyCand)
	if matchesTargetFailure(res, target) {
		t.Fatal("removing only remaining fault should stop reproducing target failure")
	}
}

func TestDDMinShrinksToRequiredPair(t *testing.T) {
	orig := makeNoisyPlan(t)
	target := TargetRule{Index: 0, Type: config.RuleAtMostOnce}

	// Fails ONLY when BOTH flt_2 and flt_5 are present.
	testFn := func(_ context.Context, cand *plan.Plan) ([]rules.Result, error) {
		if hasFaultID(cand, "flt_2") && hasFaultID(cand, "flt_5") {
			return []rules.Result{
				{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: false, Message: "shipped twice"},
			}, nil
		}
		return []rules.Result{
			{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: true},
		}, nil
	}

	art, err := DDMin(context.Background(), orig, target, nil, testFn, 3)
	if err != nil {
		t.Fatalf("DDMin failed: %v", err)
	}
	if len(art.MinimizedPlan.Faults) != 2 || !hasFaultID(art.MinimizedPlan, "flt_2") || !hasFaultID(art.MinimizedPlan, "flt_5") {
		t.Fatalf("minimized faults = %+v, want [flt_2, flt_5]", art.MinimizedPlan.Faults)
	}
}

func TestDDMinRequiresSameRuleAndHandlesFlakyTrials(t *testing.T) {
	orig := makeNoisyPlan(t)
	target := TargetRule{Index: 3, Type: config.RuleFinalState}

	var calls int
	testFn := func(_ context.Context, cand *plan.Plan) ([]rules.Result, error) {
		calls++
		// When flt_3 is missing, break a DIFFERENT rule (index 0) — must NOT count as reproducing target.
		if !hasFaultID(cand, "flt_3") {
			return []rules.Result{
				{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: false, Message: "different rule"},
				{RuleIndex: 3, Type: config.RuleFinalState, Passed: true},
			}, nil
		}
		// Reproduce target rule flakily: 1 out of every 3 calls.
		if calls%3 == 0 {
			return []rules.Result{
				{RuleIndex: 3, Type: config.RuleFinalState, Passed: false, Message: "flaky overwrite"},
			}, nil
		}
		return []rules.Result{
			{RuleIndex: 3, Type: config.RuleFinalState, Passed: true},
		}, nil
	}

	art, err := DDMin(context.Background(), orig, target, nil, testFn, 3)
	if err != nil {
		t.Fatalf("DDMin failed: %v", err)
	}
	if len(art.MinimizedPlan.Faults) != 1 || art.MinimizedPlan.Faults[0].ID != "flt_3" {
		t.Fatalf("minimized faults = %+v, want [flt_3]", art.MinimizedPlan.Faults)
	}
	if art.Reproduced.Hits != 1 || art.Reproduced.Trials != 3 {
		t.Fatalf("reproduced = %+v, want 1/3", art.Reproduced)
	}
}

func TestDDMinCrashOnlyShrinksFaultsToEmpty(t *testing.T) {
	orig := makeNoisyPlan(t)
	target := TargetRule{Index: 0, Type: config.RuleAtMostOnce}
	crashSpec := &crash.Spec{Effect: "shipment", OrderID: "ord_1", When: crash.PhaseAfter}

	testFn := func(_ context.Context, _ *plan.Plan) ([]rules.Result, error) {
		return []rules.Result{
			{RuleIndex: 0, Type: config.RuleAtMostOnce, Passed: false, Message: "crash double ship"},
		}, nil
	}

	art, err := DDMin(context.Background(), orig, target, crashSpec, testFn, 3)
	if err != nil {
		t.Fatalf("DDMin failed: %v", err)
	}
	if len(art.MinimizedPlan.Faults) != 0 {
		t.Fatalf("expected 0 faults for crash-only failure, got %+v", art.MinimizedPlan.Faults)
	}
	if art.Crash == nil || *art.Crash != *crashSpec {
		t.Fatalf("crash spec = %+v, want %+v", art.Crash, crashSpec)
	}
}

func TestDDMinErrorsWhenOriginalDoesNotReproduce(t *testing.T) {
	orig := makeNoisyPlan(t)
	target := TargetRule{Index: 3, Type: config.RuleFinalState}
	testFn := func(_ context.Context, _ *plan.Plan) ([]rules.Result, error) {
		return []rules.Result{{RuleIndex: 3, Type: config.RuleFinalState, Passed: true}}, nil
	}
	if _, err := DDMin(context.Background(), orig, target, nil, testFn, 3); err == nil || !strings.Contains(err.Error(), "did not reproduce") {
		t.Fatalf("err = %v, want did not reproduce", err)
	}
}

func TestSaveAndLoadArtifactValidation(t *testing.T) {
	orig := makeNoisyPlan(t)
	subset := []plan.Fault{orig.Faults[2]}
	minPlan, err := BuildCandidate(orig, subset)
	if err != nil {
		t.Fatalf("BuildCandidate: %v", err)
	}
	art := &Artifact{
		Version:       SchemaVersion,
		CreatedAt:     "2027-01-01T16:20:00Z",
		Seed:          orig.Seed,
		TargetRule:    TargetRule{Index: 3, Type: config.RuleFinalState},
		Reproduced:    Reproduction{Hits: 2, Trials: 3},
		Violations:    []rules.Result{{RuleIndex: 3, Type: config.RuleFinalState, Passed: false, Message: "overwrite"}},
		OriginalPlan:  orig,
		MinimizedPlan: minPlan,
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "failure.json")
	if err := SaveArtifact(path, art); err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}

	loaded, err := LoadArtifact(path)
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if loaded.Seed != 42 || len(loaded.MinimizedPlan.Faults) != 1 || loaded.Reproduced.Hits != 2 {
		t.Fatalf("unexpected loaded artifact: %+v", loaded)
	}

	// Reject unknown fields.
	badUnknown := filepath.Join(dir, "unknown.json")
	data, _ := os.ReadFile(path)
	tampered := strings.Replace(string(data), `"version": 1,`, `"version": 1, "extra": true,`, 1)
	_ = os.WriteFile(badUnknown, []byte(tampered), 0o600)
	if _, err := LoadArtifact(badUnknown); err == nil {
		t.Fatal("expected error for unknown field")
	}

	// Reject trailing JSON token.
	badTrailing := filepath.Join(dir, "trailing.json")
	_ = os.WriteFile(badTrailing, append(data, []byte("{}")...), 0o600)
	if _, err := LoadArtifact(badTrailing); err == nil {
		t.Fatal("expected error for trailing JSON")
	}

	// Reject unsupported version.
	badVer := *art
	badVer.Version = 99
	if err := badVer.Validate(); err == nil {
		t.Fatal("expected error for unsupported version")
	}

	// Reject zero hits.
	badHits := *art
	badHits.Reproduced = Reproduction{Hits: 0, Trials: 3}
	if err := badHits.Validate(); err == nil {
		t.Fatal("expected error for zero hits")
	}

	// Reject fault not in original plan.
	badSubset := *art
	fakeFault := plan.Fault{ID: "flt_999", Type: plan.FaultDelay, EventID: "evt_1", DelayMS: 5}
	badMin, _ := BuildCandidate(orig, []plan.Fault{fakeFault})
	badSubset.MinimizedPlan = badMin
	if err := badSubset.Validate(); err == nil {
		t.Fatal("expected error for fault absent from original_plan")
	}

	// Reject tampered minimized fault keeping the same ID but different fields.
	badTampered := *art
	tamperedFault := orig.Faults[2]
	tamperedFault.EventID = "evt_1"
	tamperedFault.SwapWith = "evt_2"
	tamperedMin, err := BuildCandidate(orig, []plan.Fault{tamperedFault})
	if err != nil {
		t.Fatalf("BuildCandidate tampered: %v", err)
	}
	badTampered.MinimizedPlan = tamperedMin
	if err := badTampered.Validate(); err == nil || !strings.Contains(err.Error(), "differs from original_plan") {
		t.Fatalf("err = %v, want differs from original_plan", err)
	}
}
