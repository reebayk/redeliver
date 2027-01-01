package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"

	"github.com/reebayk/redeliver/engine/internal/config"
)

const (
	FaultDuplicate    = "duplicate"
	FaultDelay        = "delay"
	FaultReorder      = "reorder"
	FaultDropRequest  = "drop_request"
	FaultDropResponse = "drop_response"

	DefaultMaxAttempts        = 5
	DefaultMinFaults          = 1
	DefaultMaxFaults          = 6
	DefaultMaxDelayMS         = 400
	DefaultMaxDuplicateCopies = 2

	// Fixed second PCG stream constant so plan generation is independent of global state.
	planPCGStream uint64 = 0x524544454c495652
)

// Profile configures which faults the deterministic plan generator may emit and their bounds.
type Profile struct {
	MaxAttempts        int  `json:"max_attempts" yaml:"max_attempts"`
	MinFaults          int  `json:"min_faults" yaml:"min_faults"`
	MaxFaults          int  `json:"max_faults" yaml:"max_faults"`
	MaxDelayMS         int  `json:"max_delay_ms" yaml:"max_delay_ms"`
	MaxDuplicateCopies int  `json:"max_duplicate_copies" yaml:"max_duplicate_copies"`
	AllowDuplicate     bool `json:"allow_duplicate" yaml:"allow_duplicate"`
	AllowConcurrent    bool `json:"allow_concurrent" yaml:"allow_concurrent"`
	AllowDelay         bool `json:"allow_delay" yaml:"allow_delay"`
	AllowReorder       bool `json:"allow_reorder" yaml:"allow_reorder"`
	AllowDropRequest   bool `json:"allow_drop_request" yaml:"allow_drop_request"`
	AllowDropResponse  bool `json:"allow_drop_response" yaml:"allow_drop_response"`
}

// DefaultProfile returns a balanced profile covering every supported fault type.
func DefaultProfile() Profile {
	return Profile{
		MaxAttempts:        DefaultMaxAttempts,
		MinFaults:          DefaultMinFaults,
		MaxFaults:          DefaultMaxFaults,
		MaxDelayMS:         DefaultMaxDelayMS,
		MaxDuplicateCopies: DefaultMaxDuplicateCopies,
		AllowDuplicate:     true,
		AllowConcurrent:    true,
		AllowDelay:         true,
		AllowReorder:       true,
		AllowDropRequest:   true,
		AllowDropResponse:  true,
	}
}

// CleanProfile returns a profile that emits zero faults (in-order delivery).
func CleanProfile() Profile {
	return Profile{
		MaxAttempts: DefaultMaxAttempts,
		MinFaults:   0,
		MaxFaults:   0,
	}
}

// Fault describes a single deterministic perturbation applied to a delivery plan.
type Fault struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	EventID         string `json:"event_id"`
	Copies          int    `json:"copies,omitempty"`
	Concurrent      bool   `json:"concurrent,omitempty"`
	ConcurrentGroup string `json:"concurrent_group,omitempty"`
	DelayMS         int    `json:"delay_ms,omitempty"`
	SwapWith        string `json:"swap_with,omitempty"`
	Attempt         int    `json:"attempt,omitempty"`
}

// DropAction attaches a single drop fault to a specific 1-based retry attempt.
type DropAction struct {
	Attempt int    `json:"attempt"`
	Type    string `json:"type"`
}

// DeliveryStep represents one concrete delivery slot in the deterministic schedule
// derived from Events and Faults.
type DeliveryStep struct {
	Order           int          `json:"order"`
	EventID         string       `json:"event_id"`
	CopyIndex       int          `json:"copy_index"`
	ConcurrentGroup string       `json:"concurrent_group,omitempty"`
	DelayMS         int          `json:"delay_ms,omitempty"`
	Drops           []DropAction `json:"drops,omitempty"`
}

// Plan is a reproducible, JSON-serializable fault schedule produced from a seed.
// It is intentionally pure data, separate from fault execution.
type Plan struct {
	Seed        int64          `json:"seed"`
	MaxAttempts int            `json:"max_attempts"`
	Profile     Profile        `json:"profile"`
	Events      []string       `json:"events"`
	Faults      []Fault        `json:"faults"`
	Schedule    []DeliveryStep `json:"schedule"`
}

// Validate checks profile bounds and option compatibility.
func (p Profile) Validate() error {
	if p.MaxAttempts < 1 {
		return fmt.Errorf("profile max_attempts must be >= 1, got %d", p.MaxAttempts)
	}
	if (p.AllowDropRequest || p.AllowDropResponse) && p.MaxAttempts < 2 {
		return fmt.Errorf("profile max_attempts must be >= 2 when drop faults are enabled, got %d", p.MaxAttempts)
	}
	if p.MinFaults < 0 {
		return fmt.Errorf("profile min_faults must be >= 0, got %d", p.MinFaults)
	}
	if p.MaxFaults < 0 {
		return fmt.Errorf("profile max_faults must be >= 0, got %d", p.MaxFaults)
	}
	if p.MinFaults > p.MaxFaults {
		return fmt.Errorf("profile min_faults (%d) exceeds max_faults (%d)", p.MinFaults, p.MaxFaults)
	}
	if p.MaxDelayMS < 0 {
		return fmt.Errorf("profile max_delay_ms must be >= 0, got %d", p.MaxDelayMS)
	}
	if p.AllowDelay && p.MaxDelayMS < 1 {
		return fmt.Errorf("profile max_delay_ms must be >= 1 when delay is enabled, got %d", p.MaxDelayMS)
	}
	if p.MaxDuplicateCopies < 0 {
		return fmt.Errorf("profile max_duplicate_copies must be >= 0, got %d", p.MaxDuplicateCopies)
	}
	if p.AllowDuplicate && p.MaxDuplicateCopies < 1 {
		return fmt.Errorf("profile max_duplicate_copies must be >= 1 when duplicate is enabled, got %d", p.MaxDuplicateCopies)
	}
	if p.AllowConcurrent && !p.AllowDuplicate {
		return errors.New("profile allow_concurrent requires allow_duplicate to be true")
	}
	if p.MinFaults > 0 && len(p.enabledTypes(true)) == 0 {
		return errors.New("profile min_faults > 0 requires at least one enabled fault type")
	}
	return nil
}

func (p Profile) enabledTypes(allowReorder bool) []string {
	types := make([]string, 0, 5)
	if p.AllowDuplicate {
		types = append(types, FaultDuplicate)
	}
	if p.AllowDelay {
		types = append(types, FaultDelay)
	}
	if p.AllowReorder && allowReorder {
		types = append(types, FaultReorder)
	}
	if p.AllowDropRequest {
		types = append(types, FaultDropRequest)
	}
	if p.AllowDropResponse {
		types = append(types, FaultDropResponse)
	}
	return types
}

type attemptKey struct {
	eventID string
	attempt int
}

// Generate creates a deterministic Plan from events, profile, and seed using a local PCG RNG.
// It never uses global randomness.
func Generate(events []config.Event, profile Profile, seed int64) (*Plan, error) {
	if len(events) == 0 {
		return nil, errors.New("events list is empty")
	}
	eventIDs := make([]string, len(events))
	seenEvents := make(map[string]struct{}, len(events))
	for i, ev := range events {
		if strings.TrimSpace(ev.ID) == "" {
			return nil, fmt.Errorf("events[%d]: id is empty", i)
		}
		if _, dup := seenEvents[ev.ID]; dup {
			return nil, fmt.Errorf("events[%d]: duplicate event id %q", i, ev.ID)
		}
		seenEvents[ev.ID] = struct{}{}
		eventIDs[i] = ev.ID
	}

	if err := profile.Validate(); err != nil {
		return nil, err
	}

	enabled := profile.enabledTypes(len(eventIDs) >= 2)
	if profile.MinFaults > 0 && len(enabled) == 0 {
		return nil, errors.New("no enabled fault types are applicable to the provided events")
	}

	rng := rand.New(rand.NewPCG(uint64(seed), planPCGStream))

	faultCount := 0
	if profile.MaxFaults > 0 && len(enabled) > 0 {
		span := profile.MaxFaults - profile.MinFaults + 1
		faultCount = profile.MinFaults + rng.IntN(span)
	}

	faults := make([]Fault, 0, faultCount)
	usedDrops := make(map[attemptKey]struct{})
	usedConcurrentEvents := make(map[string]struct{})
	totalDropSlots := len(eventIDs) * (profile.MaxAttempts - 1)
	nextGroup := 1

	for i := 0; i < faultCount; i++ {
		candidates := make([]string, 0, len(enabled))
		for _, t := range enabled {
			if (t == FaultDropRequest || t == FaultDropResponse) && len(usedDrops) >= totalDropSlots {
				continue
			}
			candidates = append(candidates, t)
		}
		if len(candidates) == 0 {
			if len(faults) < profile.MinFaults {
				return nil, fmt.Errorf("cannot satisfy min_faults=%d: exhausted available fault slots at fault %d", profile.MinFaults, i)
			}
			break
		}

		faultType := candidates[rng.IntN(len(candidates))]
		f := Fault{
			ID:   fmt.Sprintf("flt_%d", i+1),
			Type: faultType,
		}

		switch faultType {
		case FaultDuplicate:
			f.EventID = eventIDs[rng.IntN(len(eventIDs))]
			f.Copies = 1 + rng.IntN(profile.MaxDuplicateCopies)
			_, hasConcurrent := usedConcurrentEvents[f.EventID]
			if profile.AllowConcurrent && !hasConcurrent && rng.IntN(2) == 1 {
				f.Concurrent = true
				f.ConcurrentGroup = fmt.Sprintf("cg_%d", nextGroup)
				usedConcurrentEvents[f.EventID] = struct{}{}
				nextGroup++
			}
		case FaultDelay:
			f.EventID = eventIDs[rng.IntN(len(eventIDs))]
			f.DelayMS = 1 + rng.IntN(profile.MaxDelayMS)
		case FaultReorder:
			a := rng.IntN(len(eventIDs))
			b := rng.IntN(len(eventIDs) - 1)
			if b >= a {
				b++
			}
			if a > b {
				a, b = b, a
			}
			f.EventID = eventIDs[a]
			f.SwapWith = eventIDs[b]
		case FaultDropRequest, FaultDropResponse:
			free := make([]attemptKey, 0, totalDropSlots-len(usedDrops))
			for _, id := range eventIDs {
				for attempt := 1; attempt < profile.MaxAttempts; attempt++ {
					k := attemptKey{eventID: id, attempt: attempt}
					if _, exists := usedDrops[k]; !exists {
						free = append(free, k)
					}
				}
			}
			choice := free[rng.IntN(len(free))]
			usedDrops[choice] = struct{}{}
			f.EventID = choice.eventID
			f.Attempt = choice.attempt
		default:
			return nil, fmt.Errorf("unsupported fault type %q", faultType)
		}

		faults = append(faults, f)
	}

	p := &Plan{
		Seed:        seed,
		MaxAttempts: profile.MaxAttempts,
		Profile:     profile,
		Events:      eventIDs,
		Faults:      faults,
		Schedule:    BuildSchedule(eventIDs, faults),
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("generated invalid plan: %w", err)
	}
	return p, nil
}

// Validate verifies that a Plan is internally consistent and obeys its Profile constraints.
func (p *Plan) Validate() error {
	if p == nil {
		return errors.New("plan is nil")
	}
	if err := p.Profile.Validate(); err != nil {
		return err
	}
	if p.MaxAttempts != p.Profile.MaxAttempts {
		return fmt.Errorf("plan max_attempts (%d) must match profile max_attempts (%d)", p.MaxAttempts, p.Profile.MaxAttempts)
	}
	if len(p.Events) == 0 {
		return errors.New("plan events list is empty")
	}

	eventSet := make(map[string]struct{}, len(p.Events))
	for i, id := range p.Events {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("plan events[%d] is empty", i)
		}
		if _, dup := eventSet[id]; dup {
			return fmt.Errorf("plan events[%d]: duplicate event id %q", i, id)
		}
		eventSet[id] = struct{}{}
	}

	if len(p.Faults) < p.Profile.MinFaults || len(p.Faults) > p.Profile.MaxFaults {
		return fmt.Errorf("plan fault count (%d) outside [%d, %d]", len(p.Faults), p.Profile.MinFaults, p.Profile.MaxFaults)
	}

	seenFaultIDs := make(map[string]struct{}, len(p.Faults))
	seenDrops := make(map[attemptKey]struct{})
	seenGroups := make(map[string]struct{})
	seenConcurrentEvents := make(map[string]struct{})

	for i, f := range p.Faults {
		if strings.TrimSpace(f.ID) == "" {
			return fmt.Errorf("faults[%d]: id is required", i)
		}
		if _, dup := seenFaultIDs[f.ID]; dup {
			return fmt.Errorf("faults[%d]: duplicate fault id %q", i, f.ID)
		}
		seenFaultIDs[f.ID] = struct{}{}

		if _, ok := eventSet[f.EventID]; !ok {
			return fmt.Errorf("faults[%d] (%s): unknown event_id %q", i, f.ID, f.EventID)
		}

		switch f.Type {
		case FaultDuplicate:
			if !p.Profile.AllowDuplicate {
				return fmt.Errorf("faults[%d] (%s): duplicate faults are disabled by profile", i, f.ID)
			}
			if f.Copies < 1 || f.Copies > p.Profile.MaxDuplicateCopies {
				return fmt.Errorf("faults[%d] (%s): copies %d outside [1, %d]", i, f.ID, f.Copies, p.Profile.MaxDuplicateCopies)
			}
			if f.Concurrent && !p.Profile.AllowConcurrent {
				return fmt.Errorf("faults[%d] (%s): concurrent duplicates are disabled by profile", i, f.ID)
			}
			if f.Concurrent && strings.TrimSpace(f.ConcurrentGroup) == "" {
				return fmt.Errorf("faults[%d] (%s): concurrent duplicate requires concurrent_group", i, f.ID)
			}
			if !f.Concurrent && f.ConcurrentGroup != "" {
				return fmt.Errorf("faults[%d] (%s): non-concurrent duplicate must not set concurrent_group", i, f.ID)
			}
			if f.Concurrent {
				if _, exists := seenConcurrentEvents[f.EventID]; exists {
					return fmt.Errorf("faults[%d] (%s): multiple concurrent duplicate faults for event %q", i, f.ID, f.EventID)
				}
				seenConcurrentEvents[f.EventID] = struct{}{}
				if _, exists := seenGroups[f.ConcurrentGroup]; exists {
					return fmt.Errorf("faults[%d] (%s): duplicate concurrent_group %q", i, f.ID, f.ConcurrentGroup)
				}
				seenGroups[f.ConcurrentGroup] = struct{}{}
			}
			if f.DelayMS != 0 || f.SwapWith != "" || f.Attempt != 0 {
				return fmt.Errorf("faults[%d] (%s): unexpected fields for duplicate fault", i, f.ID)
			}
		case FaultDelay:
			if !p.Profile.AllowDelay {
				return fmt.Errorf("faults[%d] (%s): delay faults are disabled by profile", i, f.ID)
			}
			if f.DelayMS < 1 || f.DelayMS > p.Profile.MaxDelayMS {
				return fmt.Errorf("faults[%d] (%s): delay_ms %d outside [1, %d]", i, f.ID, f.DelayMS, p.Profile.MaxDelayMS)
			}
			if f.Copies != 0 || f.Concurrent || f.ConcurrentGroup != "" || f.SwapWith != "" || f.Attempt != 0 {
				return fmt.Errorf("faults[%d] (%s): unexpected fields for delay fault", i, f.ID)
			}
		case FaultReorder:
			if !p.Profile.AllowReorder {
				return fmt.Errorf("faults[%d] (%s): reorder faults are disabled by profile", i, f.ID)
			}
			if _, ok := eventSet[f.SwapWith]; !ok {
				return fmt.Errorf("faults[%d] (%s): unknown swap_with event_id %q", i, f.ID, f.SwapWith)
			}
			if f.SwapWith == f.EventID {
				return fmt.Errorf("faults[%d] (%s): swap_with must differ from event_id %q", i, f.ID, f.EventID)
			}
			if f.Copies != 0 || f.Concurrent || f.ConcurrentGroup != "" || f.DelayMS != 0 || f.Attempt != 0 {
				return fmt.Errorf("faults[%d] (%s): unexpected fields for reorder fault", i, f.ID)
			}
		case FaultDropRequest, FaultDropResponse:
			if f.Type == FaultDropRequest && !p.Profile.AllowDropRequest {
				return fmt.Errorf("faults[%d] (%s): drop_request faults are disabled by profile", i, f.ID)
			}
			if f.Type == FaultDropResponse && !p.Profile.AllowDropResponse {
				return fmt.Errorf("faults[%d] (%s): drop_response faults are disabled by profile", i, f.ID)
			}
			if f.Attempt < 1 || f.Attempt >= p.MaxAttempts {
				return fmt.Errorf("faults[%d] (%s): attempt %d outside [1, %d) (final attempt cannot be dropped)", i, f.ID, f.Attempt, p.MaxAttempts)
			}
			k := attemptKey{eventID: f.EventID, attempt: f.Attempt}
			if _, exists := seenDrops[k]; exists {
				return fmt.Errorf("faults[%d] (%s): conflicting drop fault on event %q attempt %d", i, f.ID, f.EventID, f.Attempt)
			}
			seenDrops[k] = struct{}{}
			if f.Copies != 0 || f.Concurrent || f.ConcurrentGroup != "" || f.DelayMS != 0 || f.SwapWith != "" {
				return fmt.Errorf("faults[%d] (%s): unexpected fields for %s fault", i, f.ID, f.Type)
			}
		default:
			return fmt.Errorf("faults[%d] (%s): unknown fault type %q", i, f.ID, f.Type)
		}
	}

	expectedSchedule := BuildSchedule(p.Events, p.Faults)
	if !schedulesEqual(p.Schedule, expectedSchedule) {
		return errors.New("plan schedule does not match derived schedule from events and faults")
	}

	groupCounts := make(map[string]int, len(seenGroups))
	groupHasBase := make(map[string]bool, len(seenGroups))
	for _, step := range expectedSchedule {
		if step.ConcurrentGroup == "" {
			continue
		}
		groupCounts[step.ConcurrentGroup]++
		if step.CopyIndex == 0 {
			groupHasBase[step.ConcurrentGroup] = true
		}
	}
	for _, f := range p.Faults {
		if !f.Concurrent {
			continue
		}
		if !groupHasBase[f.ConcurrentGroup] || groupCounts[f.ConcurrentGroup] < 2 {
			return fmt.Errorf("concurrent_group %q must contain a base delivery and at least one duplicate copy", f.ConcurrentGroup)
		}
	}

	return nil
}

func schedulesEqual(a, b []DeliveryStep) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Order != b[i].Order ||
			a[i].EventID != b[i].EventID ||
			a[i].CopyIndex != b[i].CopyIndex ||
			a[i].ConcurrentGroup != b[i].ConcurrentGroup ||
			a[i].DelayMS != b[i].DelayMS ||
			len(a[i].Drops) != len(b[i].Drops) {
			return false
		}
		for j := range a[i].Drops {
			if a[i].Drops[j] != b[i].Drops[j] {
				return false
			}
		}
	}
	return true
}

// BuildSchedule derives the deterministic expanded delivery sequence from events and faults.
func BuildSchedule(events []string, faults []Fault) []DeliveryStep {
	steps := make([]DeliveryStep, len(events))
	for i, id := range events {
		steps[i] = DeliveryStep{
			EventID:   id,
			CopyIndex: 0,
		}
	}

	// 1. Apply reorder swaps to the base event sequence in plan order.
	for _, f := range faults {
		if f.Type != FaultReorder {
			continue
		}
		i := findBaseEvent(steps, f.EventID)
		j := findBaseEvent(steps, f.SwapWith)
		if i >= 0 && j >= 0 && i != j {
			steps[i], steps[j] = steps[j], steps[i]
		}
	}

	// 2. Accumulate delays and attempt drops per base event.
	for _, f := range faults {
		idx := findBaseEvent(steps, f.EventID)
		if idx < 0 {
			continue
		}
		switch f.Type {
		case FaultDelay:
			steps[idx].DelayMS += f.DelayMS
		case FaultDropRequest, FaultDropResponse:
			steps[idx].Drops = append(steps[idx].Drops, DropAction{
				Attempt: f.Attempt,
				Type:    f.Type,
			})
		}
	}
	for i := range steps {
		if len(steps[i].Drops) > 1 {
			sort.Slice(steps[i].Drops, func(a, b int) bool {
				if steps[i].Drops[a].Attempt != steps[i].Drops[b].Attempt {
					return steps[i].Drops[a].Attempt < steps[i].Drops[b].Attempt
				}
				return steps[i].Drops[a].Type < steps[i].Drops[b].Type
			})
		}
	}

	// 3. Expand duplicate faults immediately after their base event in deterministic order.
	nextCopy := make(map[string]int, len(events))
	for _, id := range events {
		nextCopy[id] = 1
	}
	expanded := make([]DeliveryStep, 0, len(steps))
	dupsByEvent := make(map[string][]Fault, len(events))
	for _, f := range faults {
		if f.Type == FaultDuplicate {
			dupsByEvent[f.EventID] = append(dupsByEvent[f.EventID], f)
		}
	}

	for _, base := range steps {
		dups := dupsByEvent[base.EventID]
		// If the event has any concurrent duplicate, tag the base slot with the first concurrent group.
		for _, f := range dups {
			if f.Concurrent {
				base.ConcurrentGroup = f.ConcurrentGroup
				break
			}
		}
		expanded = append(expanded, base)

		for _, f := range dups {
			for c := 0; c < f.Copies; c++ {
				copyStep := DeliveryStep{
					EventID:   base.EventID,
					CopyIndex: nextCopy[base.EventID],
				}
				nextCopy[base.EventID]++
				if f.Concurrent {
					copyStep.ConcurrentGroup = f.ConcurrentGroup
				}
				expanded = append(expanded, copyStep)
			}
		}
	}

	for i := range expanded {
		expanded[i].Order = i + 1
	}
	return expanded
}

func findBaseEvent(steps []DeliveryStep, eventID string) int {
	for i, s := range steps {
		if s.CopyIndex == 0 && s.EventID == eventID {
			return i
		}
	}
	return -1
}

// MarshalJSONPretty serializes the plan as indented deterministic JSON.
func (p *Plan) MarshalJSONPretty() ([]byte, error) {
	if p == nil {
		return nil, errors.New("plan is nil")
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal plan JSON: %w", err)
	}
	return data, nil
}
