package shrink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/crash"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
)

const (
	SchemaVersion  = 1
	DefaultRetries = 3
)

// TargetRule identifies the exact reliability rule that shrinking must keep reproducing.
type TargetRule struct {
	Index int    `json:"index"`
	Type  string `json:"type"`
}

// Reproduction records how often a minimized plan reproduced the target rule violation.
type Reproduction struct {
	Hits   int `json:"hits"`
	Trials int `json:"trials"`
}

// Artifact is the JSON schema written to failure.json and consumed by `redeliver replay`.
type Artifact struct {
	Version       int            `json:"version"`
	CreatedAt     string         `json:"created_at"`
	Seed          int64          `json:"seed"`
	TargetRule    TargetRule     `json:"target_rule"`
	Reproduced    Reproduction   `json:"reproduced"`
	Violations    []rules.Result `json:"violations"`
	OriginalPlan  *plan.Plan     `json:"original_plan"`
	MinimizedPlan *plan.Plan     `json:"minimized_plan"`
	Crash         *crash.Spec    `json:"crash,omitempty"`
}

// TrialFunc executes one candidate plan and returns the evaluated rule results.
// A non-nil error aborts shrinking as a setup/runtime error.
type TrialFunc func(ctx context.Context, candidate *plan.Plan) ([]rules.Result, error)

// BuildCandidate builds a validated plan derived from orig containing only subset.
// MinFaults is lowered to 0 so shrunk subsets remain valid against Plan.Validate().
func BuildCandidate(orig *plan.Plan, subset []plan.Fault) (*plan.Plan, error) {
	if orig == nil {
		return nil, errors.New("original plan is nil")
	}
	profile := orig.Profile
	profile.MinFaults = 0
	if len(subset) > profile.MaxFaults {
		return nil, fmt.Errorf("candidate fault count (%d) exceeds max_faults (%d)", len(subset), profile.MaxFaults)
	}

	events := make([]string, len(orig.Events))
	copy(events, orig.Events)

	faults := make([]plan.Fault, len(subset))
	copy(faults, subset)

	candidate := &plan.Plan{
		Seed:        orig.Seed,
		MaxAttempts: orig.MaxAttempts,
		Profile:     profile,
		Events:      events,
		Faults:      faults,
		Schedule:    plan.BuildSchedule(events, faults),
	}
	if err := candidate.Validate(); err != nil {
		return nil, fmt.Errorf("build candidate plan: %w", err)
	}
	return candidate, nil
}

// DDMin applies Zeller/Hildebrandt delta debugging over orig.Faults to find a 1-minimal
// subset that reproduces target in at least 1 of retries trials.
// It never returns a minimized plan unless that plan actually reproduced target.
func DDMin(
	ctx context.Context,
	orig *plan.Plan,
	target TargetRule,
	crashSpec *crash.Spec,
	testFn TrialFunc,
	retries int,
) (*Artifact, error) {
	if err := orig.Validate(); err != nil {
		return nil, fmt.Errorf("invalid original plan: %w", err)
	}
	if err := validateTargetRule(target); err != nil {
		return nil, err
	}
	if crashSpec != nil {
		if err := crashSpec.Validate(); err != nil {
			return nil, fmt.Errorf("invalid crash spec: %w", err)
		}
	}
	if testFn == nil {
		return nil, errors.New("trial function is nil")
	}
	if retries <= 0 {
		retries = DefaultRetries
	}

	runTrials := func(subset []plan.Fault) (hits int, trials int, violations []rules.Result, err error) {
		candidate, err := BuildCandidate(orig, subset)
		if err != nil {
			return 0, 0, nil, err
		}
		for i := 0; i < retries; i++ {
			if err := ctx.Err(); err != nil {
				return 0, 0, nil, fmt.Errorf("shrinking cancelled: %w", err)
			}
			results, err := testFn(ctx, candidate)
			if err != nil {
				return 0, 0, nil, err
			}
			trials++
			if matchesTargetFailure(results, target) {
				hits++
				violations = rules.Failed(results)
			}
		}
		return hits, trials, violations, nil
	}

	// Confirm the original plan actually reproduces the target violation.
	bestHits, bestTrials, bestViolations, err := runTrials(orig.Faults)
	if err != nil {
		return nil, fmt.Errorf("verify original plan: %w", err)
	}
	if bestHits == 0 {
		return nil, fmt.Errorf("original plan did not reproduce target rule [%d] %s in %d trials", target.Index, target.Type, bestTrials)
	}

	current := make([]plan.Fault, len(orig.Faults))
	copy(current, orig.Faults)

	// Fast path: if removing all faults still reproduces (e.g. crash-only or clean-run bug),
	// the empty fault list is already 1-minimal.
	if len(current) > 0 {
		hits, trials, violations, err := runTrials(nil)
		if err != nil {
			return nil, fmt.Errorf("test empty fault subset: %w", err)
		}
		if hits > 0 {
			current = []plan.Fault{}
			bestHits = hits
			bestTrials = trials
			bestViolations = violations
		}
	}

	// Classic ddmin complement reduction loop.
	n := 2
	for len(current) >= 2 {
		if n > len(current) {
			n = len(current)
		}
		reduced := false
		for i := 0; i < n; i++ {
			start, end := chunkBounds(len(current), n, i)
			complement := make([]plan.Fault, 0, len(current)-(end-start))
			complement = append(complement, current[:start]...)
			complement = append(complement, current[end:]...)

			hits, trials, violations, err := runTrials(complement)
			if err != nil {
				return nil, fmt.Errorf("test candidate subset (n=%d chunk=%d): %w", n, i, err)
			}
			if hits > 0 {
				current = complement
				bestHits = hits
				bestTrials = trials
				bestViolations = violations
				if n-1 > 2 {
					n--
				} else {
					n = 2
				}
				reduced = true
				break
			}
		}

		if !reduced {
			if n >= len(current) {
				// Every single-element complement was tested and failed to reproduce:
				// current is 1-minimal.
				break
			}
			n *= 2
			if n > len(current) {
				n = len(current)
			}
		}
	}

	minimizedPlan, err := BuildCandidate(orig, current)
	if err != nil {
		return nil, fmt.Errorf("build final minimized plan: %w", err)
	}

	origCopy, err := clonePlan(orig)
	if err != nil {
		return nil, err
	}
	var crashCopy *crash.Spec
	if crashSpec != nil {
		cs := *crashSpec
		crashCopy = &cs
	}

	artifact := &Artifact{
		Version:       SchemaVersion,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Seed:          orig.Seed,
		TargetRule:    target,
		Reproduced:    Reproduction{Hits: bestHits, Trials: bestTrials},
		Violations:    bestViolations,
		OriginalPlan:  origCopy,
		MinimizedPlan: minimizedPlan,
		Crash:         crashCopy,
	}
	if err := artifact.Validate(); err != nil {
		return nil, fmt.Errorf("generated invalid artifact: %w", err)
	}
	return artifact, nil
}

// Validate checks artifact version, rule/reproduction fields, plan integrity, and subset relationship.
func (a *Artifact) Validate() error {
	if a == nil {
		return errors.New("failure artifact is nil")
	}
	if a.Version != SchemaVersion {
		return fmt.Errorf("unsupported failure artifact version %d (expected %d)", a.Version, SchemaVersion)
	}
	if strings.TrimSpace(a.CreatedAt) == "" {
		return errors.New("failure artifact created_at is required")
	}
	if _, err := time.Parse(time.RFC3339, a.CreatedAt); err != nil {
		return fmt.Errorf("failure artifact created_at must be RFC3339: %w", err)
	}
	if err := validateTargetRule(a.TargetRule); err != nil {
		return err
	}
	if a.Reproduced.Trials < 1 {
		return fmt.Errorf("failure artifact reproduced.trials must be >= 1, got %d", a.Reproduced.Trials)
	}
	if a.Reproduced.Hits < 1 || a.Reproduced.Hits > a.Reproduced.Trials {
		return fmt.Errorf("failure artifact reproduced.hits (%d) must be in [1, %d]", a.Reproduced.Hits, a.Reproduced.Trials)
	}
	if !matchesTargetFailure(a.Violations, a.TargetRule) {
		return fmt.Errorf("failure artifact violations must include failing target rule [%d] %s", a.TargetRule.Index, a.TargetRule.Type)
	}
	if err := a.OriginalPlan.Validate(); err != nil {
		return fmt.Errorf("failure artifact original_plan invalid: %w", err)
	}
	if err := a.MinimizedPlan.Validate(); err != nil {
		return fmt.Errorf("failure artifact minimized_plan invalid: %w", err)
	}
	if a.OriginalPlan.Seed != a.Seed || a.MinimizedPlan.Seed != a.Seed {
		return errors.New("failure artifact seed must match original_plan and minimized_plan seeds")
	}
	if !stringSlicesEqual(a.OriginalPlan.Events, a.MinimizedPlan.Events) {
		return errors.New("failure artifact minimized_plan events must match original_plan events")
	}

	origFaults := make(map[string]plan.Fault, len(a.OriginalPlan.Faults))
	for _, f := range a.OriginalPlan.Faults {
		origFaults[f.ID] = f
	}
	for _, f := range a.MinimizedPlan.Faults {
		orig, ok := origFaults[f.ID]
		if !ok {
			return fmt.Errorf("failure artifact minimized_plan contains fault %q not present in original_plan", f.ID)
		}
		if orig != f {
			return fmt.Errorf("failure artifact minimized_plan fault %q differs from original_plan", f.ID)
		}
	}
	if a.Crash != nil {
		if err := a.Crash.Validate(); err != nil {
			return fmt.Errorf("failure artifact crash invalid: %w", err)
		}
	}
	return nil
}

// SaveArtifact validates and writes the failure artifact as indented JSON.
func SaveArtifact(path string, a *Artifact) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("failure artifact path is empty")
	}
	if err := a.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal failure artifact: %w", err)
	}
	data = append(data, '\n')

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create artifact directory %q: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write failure artifact %q: %w", path, err)
	}
	return nil
}

// LoadArtifact reads, strictly parses, and validates a saved failure.json file.
func LoadArtifact(path string) (*Artifact, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("failure artifact path is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read failure artifact %q: %w", path, err)
	}

	var a Artifact
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("parse failure artifact %q: %w", path, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("parse failure artifact %q: unexpected trailing JSON value", path)
		}
		return nil, fmt.Errorf("parse failure artifact %q: invalid trailing content: %w", path, err)
	}
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("invalid failure artifact %q: %w", path, err)
	}
	return &a, nil
}

func validateTargetRule(target TargetRule) error {
	if target.Index < 0 {
		return fmt.Errorf("target_rule.index must be >= 0, got %d", target.Index)
	}
	switch target.Type {
	case config.RuleAtMostOnce, config.RuleExactlyOnce, config.RuleFinalState:
		return nil
	default:
		return fmt.Errorf("unknown target_rule.type %q", target.Type)
	}
}

func matchesTargetFailure(results []rules.Result, target TargetRule) bool {
	for _, r := range results {
		if r.RuleIndex == target.Index && r.Type == target.Type && !r.Passed {
			return true
		}
	}
	return false
}

func chunkBounds(length, n, index int) (start, end int) {
	base := length / n
	rem := length % n
	start = index*base + min(index, rem)
	end = start + base
	if index < rem {
		end++
	}
	return start, end
}

func clonePlan(p *plan.Plan) (*plan.Plan, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("clone plan: %w", err)
	}
	var out plan.Plan
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("clone plan: %w", err)
	}
	return &out, nil
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
