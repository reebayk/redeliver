package plan

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/reebayk/redeliver/engine/internal/config"
)

func sampleEvents() []config.Event {
	return []config.Event{
		{ID: "evt_1", Type: config.EventPaymentSucceeded, Data: config.EventData{OrderID: "ord_1", AmountCents: 1200}},
		{ID: "evt_2", Type: config.EventPaymentSucceeded, Data: config.EventData{OrderID: "ord_2", AmountCents: 1800}},
		{ID: "evt_3", Type: config.EventPaymentRefunded, Data: config.EventData{OrderID: "ord_2", AmountCents: 1800}},
	}
}

func TestGenerateSameSeedProducesIdenticalJSON(t *testing.T) {
	events := sampleEvents()
	profile := DefaultProfile()

	for _, seed := range []int64{0, 1, 42, -99, 123456789} {
		p1, err := Generate(events, profile, seed)
		if err != nil {
			t.Fatalf("seed %d first generate: %v", seed, err)
		}
		p2, err := Generate(events, profile, seed)
		if err != nil {
			t.Fatalf("seed %d second generate: %v", seed, err)
		}

		j1, err := p1.MarshalJSONPretty()
		if err != nil {
			t.Fatalf("seed %d marshal p1: %v", seed, err)
		}
		j2, err := p2.MarshalJSONPretty()
		if err != nil {
			t.Fatalf("seed %d marshal p2: %v", seed, err)
		}
		if !bytes.Equal(j1, j2) {
			t.Fatalf("seed %d produced non-identical JSON:\n--- p1 ---\n%s\n--- p2 ---\n%s", seed, j1, j2)
		}

		// Round-trip deserialization must validate cleanly.
		var decoded Plan
		if err := json.Unmarshal(j1, &decoded); err != nil {
			t.Fatalf("seed %d unmarshal: %v", seed, err)
		}
		if err := decoded.Validate(); err != nil {
			t.Fatalf("seed %d decoded plan invalid: %v", seed, err)
		}
	}
}

func TestGenerateDifferentSeedsProduceDifferentPlans(t *testing.T) {
	events := sampleEvents()
	profile := DefaultProfile()

	unique := make(map[string]struct{})
	for seed := int64(1); seed <= 20; seed++ {
		p, err := Generate(events, profile, seed)
		if err != nil {
			t.Fatalf("seed %d generate: %v", seed, err)
		}
		data, err := p.MarshalJSONPretty()
		if err != nil {
			t.Fatalf("seed %d marshal: %v", seed, err)
		}
		unique[string(data)] = struct{}{}
	}
	if len(unique) < 5 {
		t.Fatalf("expected diverse plans across 20 seeds, got only %d distinct JSON outputs", len(unique))
	}
}

func TestGenerateRespectsConstraintsAcrossSeeds(t *testing.T) {
	events := sampleEvents()
	eventSet := map[string]struct{}{"evt_1": {}, "evt_2": {}, "evt_3": {}}
	profile := Profile{
		MaxAttempts:        5,
		MinFaults:          2,
		MaxFaults:          6,
		MaxDelayMS:         250,
		MaxDuplicateCopies: 2,
		AllowDuplicate:     true,
		AllowConcurrent:    true,
		AllowDelay:         true,
		AllowReorder:       true,
		AllowDropRequest:   true,
		AllowDropResponse:  true,
	}

	seenTypes := make(map[string]bool)
	seenConcurrent := false
	seenSequentialDup := false

	for seed := int64(1); seed <= 200; seed++ {
		p, err := Generate(events, profile, seed)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("seed %d invalid plan: %v", seed, err)
		}
		if len(p.Faults) < profile.MinFaults || len(p.Faults) > profile.MaxFaults {
			t.Fatalf("seed %d fault count = %d, want [%d, %d]", seed, len(p.Faults), profile.MinFaults, profile.MaxFaults)
		}
		for _, f := range p.Faults {
			seenTypes[f.Type] = true
			if _, ok := eventSet[f.EventID]; !ok {
				t.Fatalf("seed %d fault %s references unknown event %q", seed, f.ID, f.EventID)
			}
			if f.Type == FaultDuplicate {
				if f.Concurrent {
					seenConcurrent = true
					if f.ConcurrentGroup == "" {
						t.Fatalf("seed %d concurrent duplicate missing group", seed)
					}
				} else {
					seenSequentialDup = true
					if f.ConcurrentGroup != "" {
						t.Fatalf("seed %d sequential duplicate must not set group", seed)
					}
				}
			}
			if f.Type == FaultDropRequest || f.Type == FaultDropResponse {
				if f.Attempt < 1 || f.Attempt >= profile.MaxAttempts {
					t.Fatalf("seed %d drop fault %s targets invalid attempt %d", seed, f.ID, f.Attempt)
				}
			}
		}
	}

	for _, required := range []string{FaultDuplicate, FaultDelay, FaultReorder, FaultDropRequest, FaultDropResponse} {
		if !seenTypes[required] {
			t.Errorf("expected fault type %q to appear across 200 seeds", required)
		}
	}
	if !seenConcurrent {
		t.Error("expected concurrent duplicate fault to appear across 200 seeds")
	}
	if !seenSequentialDup {
		t.Error("expected non-concurrent duplicate fault to appear across 200 seeds")
	}
}

func TestGenerateEachFaultTypeIndividually(t *testing.T) {
	events := sampleEvents()
	tests := []struct {
		name      string
		profile   Profile
		wantType  string
		checkFunc func(*testing.T, *Plan)
	}{
		{
			name: "duplicate only (sequential)",
			profile: Profile{
				MaxAttempts: 5, MinFaults: 2, MaxFaults: 2, MaxDuplicateCopies: 2,
				AllowDuplicate: true,
			},
			wantType: FaultDuplicate,
			checkFunc: func(t *testing.T, p *Plan) {
				for _, f := range p.Faults {
					if f.Concurrent || f.ConcurrentGroup != "" {
						t.Fatalf("expected non-concurrent duplicate, got %+v", f)
					}
				}
			},
		},
		{
			name: "delay only",
			profile: Profile{
				MaxAttempts: 5, MinFaults: 2, MaxFaults: 2, MaxDelayMS: 100,
				AllowDelay: true,
			},
			wantType: FaultDelay,
			checkFunc: func(t *testing.T, p *Plan) {
				for _, f := range p.Faults {
					if f.DelayMS < 1 || f.DelayMS > 100 {
						t.Fatalf("delay_ms out of bounds: %+v", f)
					}
				}
			},
		},
		{
			name: "reorder only",
			profile: Profile{
				MaxAttempts: 5, MinFaults: 2, MaxFaults: 2,
				AllowReorder: true,
			},
			wantType: FaultReorder,
			checkFunc: func(t *testing.T, p *Plan) {
				for _, f := range p.Faults {
					if f.SwapWith == "" || f.SwapWith == f.EventID {
						t.Fatalf("invalid reorder fault: %+v", f)
					}
				}
			},
		},
		{
			name: "drop_request only",
			profile: Profile{
				MaxAttempts: 3, MinFaults: 2, MaxFaults: 2,
				AllowDropRequest: true,
			},
			wantType: FaultDropRequest,
			checkFunc: func(t *testing.T, p *Plan) {
				for _, f := range p.Faults {
					if f.Attempt < 1 || f.Attempt >= 3 {
						t.Fatalf("drop_request must not hit final attempt: %+v", f)
					}
				}
			},
		},
		{
			name: "drop_response only",
			profile: Profile{
				MaxAttempts: 3, MinFaults: 2, MaxFaults: 2,
				AllowDropResponse: true,
			},
			wantType: FaultDropResponse,
			checkFunc: func(t *testing.T, p *Plan) {
				for _, f := range p.Faults {
					if f.Attempt < 1 || f.Attempt >= 3 {
						t.Fatalf("drop_response must not hit final attempt: %+v", f)
					}
				}
			},
		},
		{
			name:     "clean profile emits zero faults",
			profile:  CleanProfile(),
			wantType: "",
			checkFunc: func(t *testing.T, p *Plan) {
				if len(p.Faults) != 0 {
					t.Fatalf("expected 0 faults, got %d", len(p.Faults))
				}
				if len(p.Schedule) != len(events) {
					t.Fatalf("expected %d schedule steps, got %d", len(events), len(p.Schedule))
				}
				for i, s := range p.Schedule {
					if s.Order != i+1 || s.EventID != events[i].ID || s.CopyIndex != 0 {
						t.Fatalf("unexpected clean schedule step %d: %+v", i, s)
					}
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Generate(events, tc.profile, 7)
			if err != nil {
				t.Fatalf("Generate failed: %v", err)
			}
			for _, f := range p.Faults {
				if f.Type != tc.wantType {
					t.Fatalf("fault type = %q, want %q", f.Type, tc.wantType)
				}
			}
			tc.checkFunc(t, p)
		})
	}
}

func TestConcurrentDuplicateSchedulingIsDeterministic(t *testing.T) {
	events := []string{"evt_1", "evt_2", "evt_3"}
	faults := []Fault{
		{ID: "flt_1", Type: FaultDuplicate, EventID: "evt_1", Copies: 2, Concurrent: true, ConcurrentGroup: "cg_1"},
		{ID: "flt_2", Type: FaultDuplicate, EventID: "evt_2", Copies: 1, Concurrent: false},
	}

	s1 := BuildSchedule(events, faults)
	s2 := BuildSchedule(events, faults)

	b1, _ := json.Marshal(s1)
	b2, _ := json.Marshal(s2)
	if !bytes.Equal(b1, b2) {
		t.Fatalf("schedules differ:\n%s\n%s", b1, b2)
	}

	if len(s1) != 6 {
		t.Fatalf("schedule length = %d, want 6: %+v", len(s1), s1)
	}
	// evt_1 base + 2 concurrent copies share cg_1 in copy_index order 0, 1, 2.
	for i := 0; i < 3; i++ {
		if s1[i].EventID != "evt_1" || s1[i].CopyIndex != i || s1[i].ConcurrentGroup != "cg_1" || s1[i].Order != i+1 {
			t.Fatalf("slot %d = %+v, want evt_1 copy %d in cg_1", i, s1[i], i)
		}
	}
	// evt_2 base + 1 sequential copy have no ConcurrentGroup.
	if s1[3].EventID != "evt_2" || s1[3].CopyIndex != 0 || s1[3].ConcurrentGroup != "" {
		t.Fatalf("slot 3 = %+v, want sequential evt_2 base", s1[3])
	}
	if s1[4].EventID != "evt_2" || s1[4].CopyIndex != 1 || s1[4].ConcurrentGroup != "" {
		t.Fatalf("slot 4 = %+v, want sequential evt_2 copy 1", s1[4])
	}
	if s1[5].EventID != "evt_3" || s1[5].CopyIndex != 0 || s1[5].Order != 6 {
		t.Fatalf("slot 5 = %+v, want evt_3 base at order 6", s1[5])
	}
}

func TestProfileAndPlanValidationErrors(t *testing.T) {
	events := sampleEvents()
	profileTests := []struct {
		name    string
		profile Profile
		wantErr string
	}{
		{name: "max_attempts zero", profile: Profile{MaxAttempts: 0}, wantErr: "max_attempts"},
		{name: "drop with max_attempts 1", profile: Profile{MaxAttempts: 1, AllowDropRequest: true}, wantErr: "max_attempts"},
		{name: "min > max", profile: Profile{MaxAttempts: 5, MinFaults: 3, MaxFaults: 1, AllowDelay: true, MaxDelayMS: 10}, wantErr: "exceeds"},
		{name: "delay enabled without max_delay_ms", profile: Profile{MaxAttempts: 5, AllowDelay: true, MaxDelayMS: 0}, wantErr: "max_delay_ms"},
		{name: "duplicate enabled without copies", profile: Profile{MaxAttempts: 5, AllowDuplicate: true, MaxDuplicateCopies: 0}, wantErr: "max_duplicate_copies"},
		{name: "concurrent without duplicate", profile: Profile{MaxAttempts: 5, AllowConcurrent: true}, wantErr: "allow_duplicate"},
		{name: "min_faults > 0 with no enabled types", profile: Profile{MaxAttempts: 5, MinFaults: 1, MaxFaults: 1}, wantErr: "at least one enabled fault type"},
	}

	for _, tc := range profileTests {
		t.Run("profile/"+tc.name, func(t *testing.T) {
			_, err := Generate(events, tc.profile, 1)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	t.Run("single event reorder only with min_faults > 0", func(t *testing.T) {
		one := []config.Event{events[0]}
		p := Profile{MaxAttempts: 5, MinFaults: 1, MaxFaults: 1, AllowReorder: true}
		if _, err := Generate(one, p, 1); err == nil {
			t.Fatal("expected error when reorder is the only fault with 1 event")
		}
	})

	t.Run("empty events list", func(t *testing.T) {
		if _, err := Generate(nil, DefaultProfile(), 1); err == nil {
			t.Fatal("expected error for empty events")
		}
	})

	t.Run("duplicate event IDs rejected", func(t *testing.T) {
		dup := []config.Event{events[0], events[0]}
		if _, err := Generate(dup, DefaultProfile(), 1); err == nil {
			t.Fatal("expected error for duplicate event IDs")
		}
	})

	planTests := []struct {
		name    string
		fault   Fault
		wantErr string
	}{
		{name: "unknown fault type", fault: Fault{ID: "f1", Type: "crash", EventID: "evt_1"}, wantErr: "unknown fault type"},
		{name: "unknown event id", fault: Fault{ID: "f1", Type: FaultDelay, EventID: "evt_99", DelayMS: 10}, wantErr: "unknown event_id"},
		{name: "drop on final attempt", fault: Fault{ID: "f1", Type: FaultDropRequest, EventID: "evt_1", Attempt: 5}, wantErr: "final attempt"},
		{name: "concurrent missing group", fault: Fault{ID: "f1", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true}, wantErr: "concurrent_group"},
		{name: "non-concurrent with group", fault: Fault{ID: "f1", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: false, ConcurrentGroup: "cg_1"}, wantErr: "must not set concurrent_group"},
		{name: "reorder same event", fault: Fault{ID: "f1", Type: FaultReorder, EventID: "evt_1", SwapWith: "evt_1"}, wantErr: "must differ"},
		{name: "unexpected field on delay", fault: Fault{ID: "f1", Type: FaultDelay, EventID: "evt_1", DelayMS: 10, Attempt: 1}, wantErr: "unexpected fields"},
	}

	for _, tc := range planTests {
		t.Run("validate/"+tc.name, func(t *testing.T) {
			p := &Plan{
				Seed:        1,
				MaxAttempts: 5,
				Profile:     DefaultProfile(),
				Events:      []string{"evt_1", "evt_2", "evt_3"},
				Faults:      []Fault{tc.fault},
			}
			err := p.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	t.Run("validate/conflicting drops on same attempt", func(t *testing.T) {
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     DefaultProfile(),
			Events:      []string{"evt_1", "evt_2"},
			Faults: []Fault{
				{ID: "f1", Type: FaultDropRequest, EventID: "evt_1", Attempt: 1},
				{ID: "f2", Type: FaultDropResponse, EventID: "evt_1", Attempt: 1},
			},
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "conflicting drop fault") {
			t.Fatalf("err = %v, want conflicting drop fault", err)
		}
	})
}

func TestGenerateExhaustsDropSlotsWithoutInfiniteLoop(t *testing.T) {
	events := []config.Event{sampleEvents()[0]}
	profile := Profile{
		MaxAttempts:      2, // Only 1 droppable slot (evt_1, attempt 1).
		MinFaults:        1,
		MaxFaults:        3,
		AllowDropRequest: true,
	}
	p, err := Generate(events, profile, 123)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if len(p.Faults) != 1 {
		t.Fatalf("expected 1 fault (only 1 drop slot available), got %d", len(p.Faults))
	}
	if p.Faults[0].EventID != "evt_1" || p.Faults[0].Attempt != 1 {
		t.Fatalf("unexpected fault: %+v", p.Faults[0])
	}
}

func TestGenerateDropOnlyMinFaultsExceedsSlots(t *testing.T) {
	events := []config.Event{sampleEvents()[0]}
	profile := Profile{
		MaxAttempts:      2, // Only 1 droppable slot (evt_1, attempt 1).
		MinFaults:        2,
		MaxFaults:        3,
		AllowDropRequest: true,
	}
	_, err := Generate(events, profile, 9)
	if err == nil || !strings.Contains(err.Error(), "cannot satisfy min_faults=2") {
		t.Fatalf("err = %v, want min_faults exhaustion error", err)
	}
}

func TestScheduleValidationRejectsMissingAndTamperedSchedules(t *testing.T) {
	events := sampleEvents()
	base, err := Generate(events, Profile{
		MaxAttempts:        5,
		MinFaults:          2,
		MaxFaults:          2,
		MaxDuplicateCopies: 1,
		AllowDuplicate:     true,
		AllowConcurrent:    true,
		AllowDropResponse:  true,
	}, 11)
	if err != nil {
		t.Fatalf("Generate base plan: %v", err)
	}

	raw, err := base.MarshalJSONPretty()
	if err != nil {
		t.Fatalf("marshal base: %v", err)
	}

	clone := func() Plan {
		t.Helper()
		var p Plan
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("unmarshal clone: %v", err)
		}
		return p
	}

	// Clean round trip must remain valid.
	roundTrip := clone()
	if err := roundTrip.Validate(); err != nil {
		t.Fatalf("valid round-trip failed: %v", err)
	}

	t.Run("missing schedule", func(t *testing.T) {
		p := clone()
		p.Schedule = nil
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "schedule does not match") {
			t.Fatalf("err = %v, want schedule mismatch", err)
		}
	})

	t.Run("modified delay in schedule", func(t *testing.T) {
		p := clone()
		p.Schedule[0].DelayMS = 999
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "schedule does not match") {
			t.Fatalf("err = %v, want schedule mismatch", err)
		}
	})

	t.Run("reordered schedule entries", func(t *testing.T) {
		p := clone()
		p.Schedule[0], p.Schedule[1] = p.Schedule[1], p.Schedule[0]
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "schedule does not match") {
			t.Fatalf("err = %v, want schedule mismatch", err)
		}
	})

	t.Run("tampered drop on final attempt in schedule", func(t *testing.T) {
		p := clone()
		p.Schedule[0].Drops = append(p.Schedule[0].Drops, DropAction{Attempt: p.MaxAttempts, Type: FaultDropRequest})
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "schedule does not match") {
			t.Fatalf("err = %v, want schedule mismatch", err)
		}
	})
}

func TestConcurrentDuplicateGroupConstraints(t *testing.T) {
	t.Run("rejects multiple concurrent duplicate faults on same event", func(t *testing.T) {
		faults := []Fault{
			{ID: "f1", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_1"},
			{ID: "f2", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_2"},
		}
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     DefaultProfile(),
			Events:      []string{"evt_1", "evt_2"},
			Faults:      faults,
			Schedule:    BuildSchedule([]string{"evt_1", "evt_2"}, faults),
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "multiple concurrent duplicate faults") {
			t.Fatalf("err = %v, want multiple concurrent duplicate faults error", err)
		}
	})

	t.Run("rejects duplicate concurrent_group across faults", func(t *testing.T) {
		faults := []Fault{
			{ID: "f1", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_1"},
			{ID: "f2", Type: FaultDuplicate, EventID: "evt_2", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_1"},
		}
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     DefaultProfile(),
			Events:      []string{"evt_1", "evt_2"},
			Faults:      faults,
			Schedule:    BuildSchedule([]string{"evt_1", "evt_2"}, faults),
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate concurrent_group") {
			t.Fatalf("err = %v, want duplicate concurrent_group error", err)
		}
	})

	t.Run("allows sequential plus concurrent duplicate on same event", func(t *testing.T) {
		faults := []Fault{
			{ID: "f1", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: true, ConcurrentGroup: "cg_1"},
			{ID: "f2", Type: FaultDuplicate, EventID: "evt_1", Copies: 1, Concurrent: false},
		}
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     DefaultProfile(),
			Events:      []string{"evt_1", "evt_2"},
			Faults:      faults,
			Schedule:    BuildSchedule([]string{"evt_1", "evt_2"}, faults),
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("expected valid mixed sequential+concurrent duplicates, got: %v", err)
		}
		// evt_1 base (cg_1), copy 1 (cg_1), copy 2 (sequential, empty group), evt_2 base.
		if len(p.Schedule) != 4 {
			t.Fatalf("schedule len = %d, want 4", len(p.Schedule))
		}
		if p.Schedule[0].ConcurrentGroup != "cg_1" || p.Schedule[1].ConcurrentGroup != "cg_1" || p.Schedule[2].ConcurrentGroup != "" {
			t.Fatalf("unexpected concurrent group layout: %+v", p.Schedule)
		}
	})

	t.Run("generator enforces at most one concurrent duplicate per event", func(t *testing.T) {
		events := []config.Event{sampleEvents()[0]}
		profile := Profile{
			MaxAttempts:        5,
			MinFaults:          4,
			MaxFaults:          4,
			MaxDuplicateCopies: 2,
			AllowDuplicate:     true,
			AllowConcurrent:    true,
		}
		for seed := int64(1); seed <= 50; seed++ {
			p, err := Generate(events, profile, seed)
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			concurrentCount := 0
			for _, f := range p.Faults {
				if f.Concurrent {
					concurrentCount++
				}
			}
			if concurrentCount > 1 {
				t.Fatalf("seed %d generated %d concurrent duplicate faults for one event", seed, concurrentCount)
			}
		}
	})
}

func TestBuildScheduleTransforms(t *testing.T) {
	t.Run("sequential reorder swaps", func(t *testing.T) {
		events := []string{"evt_1", "evt_2", "evt_3"}
		faults := []Fault{
			{ID: "f1", Type: FaultReorder, EventID: "evt_1", SwapWith: "evt_2"}, // evt_2, evt_1, evt_3
			{ID: "f2", Type: FaultReorder, EventID: "evt_1", SwapWith: "evt_3"}, // evt_2, evt_3, evt_1
		}
		sched := BuildSchedule(events, faults)
		got := []string{sched[0].EventID, sched[1].EventID, sched[2].EventID}
		want := []string{"evt_2", "evt_3", "evt_1"}
		for i := range want {
			if got[i] != want[i] || sched[i].Order != i+1 {
				t.Fatalf("schedule order = %+v, want %v", sched, want)
			}
		}
	})

	t.Run("multiple delays sum on base event", func(t *testing.T) {
		events := []string{"evt_1", "evt_2"}
		faults := []Fault{
			{ID: "f1", Type: FaultDelay, EventID: "evt_1", DelayMS: 120},
			{ID: "f2", Type: FaultDelay, EventID: "evt_1", DelayMS: 80},
		}
		sched := BuildSchedule(events, faults)
		if sched[0].DelayMS != 200 || sched[1].DelayMS != 0 {
			t.Fatalf("delays = (%d, %d), want (200, 0)", sched[0].DelayMS, sched[1].DelayMS)
		}
	})

	t.Run("multiple drops sorted by attempt and type", func(t *testing.T) {
		events := []string{"evt_1"}
		faults := []Fault{
			{ID: "f1", Type: FaultDropResponse, EventID: "evt_1", Attempt: 3},
			{ID: "f2", Type: FaultDropRequest, EventID: "evt_1", Attempt: 1},
			{ID: "f3", Type: FaultDropResponse, EventID: "evt_1", Attempt: 2},
		}
		sched := BuildSchedule(events, faults)
		if len(sched[0].Drops) != 3 {
			t.Fatalf("drops len = %d, want 3", len(sched[0].Drops))
		}
		want := []DropAction{
			{Attempt: 1, Type: FaultDropRequest},
			{Attempt: 2, Type: FaultDropResponse},
			{Attempt: 3, Type: FaultDropResponse},
		}
		for i := range want {
			if sched[0].Drops[i] != want[i] {
				t.Fatalf("drops = %+v, want %+v", sched[0].Drops, want)
			}
		}
	})
}

func TestValidatePlanMetadataErrors(t *testing.T) {
	events := []string{"evt_1", "evt_2"}

	t.Run("plan max_attempts mismatch", func(t *testing.T) {
		p := &Plan{
			Seed:        1,
			MaxAttempts: 4,
			Profile:     DefaultProfile(),
			Events:      events,
			Faults:      []Fault{{ID: "f1", Type: FaultDelay, EventID: "evt_1", DelayMS: 10}},
		}
		p.Schedule = BuildSchedule(p.Events, p.Faults)
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "must match profile max_attempts") {
			t.Fatalf("err = %v, want max_attempts mismatch", err)
		}
	})

	t.Run("duplicate fault IDs", func(t *testing.T) {
		faults := []Fault{
			{ID: "f1", Type: FaultDelay, EventID: "evt_1", DelayMS: 10},
			{ID: "f1", Type: FaultDelay, EventID: "evt_2", DelayMS: 20},
		}
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     DefaultProfile(),
			Events:      events,
			Faults:      faults,
			Schedule:    BuildSchedule(events, faults),
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate fault id") {
			t.Fatalf("err = %v, want duplicate fault id", err)
		}
	})

	t.Run("fault count outside bounds", func(t *testing.T) {
		profile := DefaultProfile()
		profile.MinFaults = 2
		profile.MaxFaults = 3
		faults := []Fault{{ID: "f1", Type: FaultDelay, EventID: "evt_1", DelayMS: 10}}
		p := &Plan{
			Seed:        1,
			MaxAttempts: 5,
			Profile:     profile,
			Events:      events,
			Faults:      faults,
			Schedule:    BuildSchedule(events, faults),
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "outside [2, 3]") {
			t.Fatalf("err = %v, want fault count outside bounds", err)
		}
	})
}
