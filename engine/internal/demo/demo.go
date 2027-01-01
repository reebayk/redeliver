package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reebayk/redeliver/engine/internal/config"
	"github.com/reebayk/redeliver/engine/internal/plan"
	"github.com/reebayk/redeliver/engine/internal/rules"
	"github.com/reebayk/redeliver/engine/internal/runner"
	"github.com/reebayk/redeliver/engine/internal/sink"
)

const (
	PresetBuggy = "buggy"
	PresetFixed = "fixed"

	DefaultSeed       int64 = 1
	DefaultCooldown         = 2 * time.Second
	DefaultRunTimeout       = 30 * time.Second

	maxRequestBytes = 4096
)

// PresetConfig bundles the server-side configuration, events, and secret for one demo preset.
type PresetConfig struct {
	Config *config.Config
	Events []config.Event
	Secret string
}

// RunFunc executes a generated fault plan against a configured store instance.
type RunFunc func(
	ctx context.Context,
	cfg *config.Config,
	events []config.Event,
	secret string,
	p *plan.Plan,
	opts runner.Options,
) (*runner.Result, error)

// RunRequest is the strict request body accepted by POST /demo/run.
type RunRequest struct {
	Preset string `json:"preset"`
}

// Summary aggregates factual counts derived from a runner.Result.
type Summary struct {
	EventsSent          int `json:"events_sent"`
	TotalDeliveries     int `json:"total_deliveries"`
	UniqueEffects       int `json:"unique_effects"`
	DuplicateDeliveries int `json:"duplicate_deliveries"`
	ShipmentCount       int `json:"shipment_count"`
	ReceiptCount        int `json:"receipt_count"`
	DuplicateShipments  int `json:"duplicate_shipments"`
	FailedRules         int `json:"failed_rules"`
}

// TimelineEvent represents one observed event in a run's chronological timeline.
type TimelineEvent struct {
	Timestamp       string `json:"timestamp"`
	Kind            string `json:"kind"`
	EventID         string `json:"event_id,omitempty"`
	CopyIndex       int    `json:"copy_index,omitempty"`
	ConcurrentGroup string `json:"concurrent_group,omitempty"`
	Attempt         int    `json:"attempt,omitempty"`
	StatusCode      int    `json:"status_code,omitempty"`
	DurationMS      int64  `json:"duration_ms,omitempty"`
	Effect          string `json:"effect,omitempty"`
	OrderID         string `json:"order_id,omitempty"`
	IdempotencyKey  string `json:"idempotency_key,omitempty"`
	Deduplicated    *bool  `json:"deduplicated,omitempty"`
	RuleIndex       *int   `json:"rule_index,omitempty"`
	RuleType        string `json:"rule_type,omitempty"`
	Passed          *bool  `json:"passed,omitempty"`
	Message         string `json:"message,omitempty"`
}

// RunResponse is returned by POST /demo/run for both passing and failing experiment outcomes.
type RunResponse struct {
	Preset      string          `json:"preset"`
	Seed        int64           `json:"seed"`
	Passed      bool            `json:"passed"`
	Summary     Summary         `json:"summary"`
	RuleResults []rules.Result  `json:"rule_results"`
	State       json.RawMessage `json:"state"`
	Faults      []plan.Fault    `json:"faults"`
	Timeline    []TimelineEvent `json:"timeline"`
}

// Server serves GET /demo/health and POST /demo/run with single-job concurrency and rate limiting.
type Server struct {
	Presets    map[string]PresetConfig
	Seed       int64
	Profile    plan.Profile
	Cooldown   time.Duration
	RunTimeout time.Duration
	Now        func() time.Time
	RunFunc    RunFunc
	Logf       func(format string, args ...any)
	IdleSinks  map[string]*IdleSink

	mu           sync.Mutex
	running      bool
	lastFinished time.Time
}

// NewServer constructs a Server mapped to the two server-side store presets.
func NewServer(buggy, fixed PresetConfig) (*Server, error) {
	if err := validatePresetConfig(PresetBuggy, buggy); err != nil {
		return nil, err
	}
	if err := validatePresetConfig(PresetFixed, fixed); err != nil {
		return nil, err
	}
	return &Server{
		Presets: map[string]PresetConfig{
			PresetBuggy: buggy,
			PresetFixed: fixed,
		},
		Seed:       DefaultSeed,
		Profile:    plan.DefaultProfile(),
		Cooldown:   DefaultCooldown,
		RunTimeout: DefaultRunTimeout,
		Now:        time.Now,
		RunFunc:    runner.RunPlan,
	}, nil
}

func validatePresetConfig(name string, pc PresetConfig) error {
	if pc.Config == nil {
		return fmt.Errorf("preset %q: config is nil", name)
	}
	if len(pc.Events) == 0 {
		return fmt.Errorf("preset %q: events list is empty", name)
	}
	if len(pc.Config.Rules) == 0 {
		return fmt.Errorf("preset %q: rules list is empty", name)
	}
	if strings.TrimSpace(pc.Secret) == "" {
		return fmt.Errorf("preset %q: webhook secret is empty", name)
	}
	return nil
}

// Handler returns the HTTP handler exposing only /demo/health and /demo/run.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/demo/health", s.handleHealth)
	mux.HandleFunc("/demo/run", s.handleRun)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if r.URL.RawQuery != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query parameters are not allowed"})
		return
	}

	req, status, err := decodeRunRequest(w, r)
	if err != nil {
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}

	pc, ok := s.Presets[req.Preset]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid preset; expected \"buggy\" or \"fixed\""})
		return
	}
	if err := validatePresetConfig(req.Preset, pc); err != nil {
		s.logf("demo server misconfigured for preset %q: %v", req.Preset, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "demo preset is not properly configured"})
		return
	}

	retryAfter, acquired := s.tryAcquire()
	if !acquired {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "demo runner busy or cooling down; please retry shortly"})
		return
	}
	defer s.release()

	profile := s.Profile
	if profile == (plan.Profile{}) {
		profile = plan.DefaultProfile()
	}
	p, err := plan.Generate(pc.Events, profile, s.Seed)
	if err != nil {
		s.logf("demo plan generation failed (preset=%s seed=%d): %v", req.Preset, s.Seed, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate experiment plan"})
		return
	}

	timeout := s.RunTimeout
	if timeout <= 0 {
		timeout = DefaultRunTimeout
	}
	runFn := s.RunFunc
	if runFn == nil {
		runFn = runner.RunPlan
	}

	runStart := s.now().UTC()
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	var res *runner.Result
	executeRun := func() error {
		var runErr error
		res, runErr = runFn(ctx, pc.Config, pc.Events, pc.Secret, p, runner.Options{})
		return runErr
	}
	if idle := s.IdleSinks[pc.Config.Sink]; idle != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		var restoreErr error
		err, restoreErr = idle.WithPaused(stopCtx, executeRun)
		stopCancel()
		if restoreErr != nil {
			s.logf("demo idle sink restore failed (sink=%s): %v", pc.Config.Sink, restoreErr)
		}
	} else {
		err = executeRun()
	}
	if err != nil {
		s.logf("demo experiment failed (preset=%s seed=%d): %v", req.Preset, s.Seed, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "experiment execution failed"})
		return
	}
	if res == nil {
		s.logf("demo experiment returned nil result (preset=%s seed=%d)", req.Preset, s.Seed)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "experiment execution failed"})
		return
	}
	runEnd := s.now().UTC()

	resp := BuildRunResponse(req.Preset, p.Seed, res, runStart, runEnd)
	writeJSON(w, http.StatusOK, resp)
}

func decodeRunRequest(w http.ResponseWriter, r *http.Request) (RunRequest, int, error) {
	if r.Body == nil {
		return RunRequest{}, http.StatusBadRequest, errors.New("request body is required")
	}
	limited := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()

	var req RunRequest
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return RunRequest{}, http.StatusRequestEntityTooLarge, errors.New("request body too large")
		}
		if errors.Is(err, io.EOF) {
			return RunRequest{}, http.StatusBadRequest, errors.New("request body is required")
		}
		return RunRequest{}, http.StatusBadRequest, errors.New("invalid JSON request body")
	}

	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return RunRequest{}, http.StatusRequestEntityTooLarge, errors.New("request body too large")
		}
		return RunRequest{}, http.StatusBadRequest, errors.New("unexpected trailing JSON content")
	}

	if req.Preset != PresetBuggy && req.Preset != PresetFixed {
		return RunRequest{}, http.StatusBadRequest, errors.New("invalid preset; expected \"buggy\" or \"fixed\"")
	}
	return req, http.StatusOK, nil
}

func (s *Server) tryAcquire() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return time.Second, false
	}
	cooldown := s.cooldown()
	if !s.lastFinished.IsZero() && cooldown > 0 {
		elapsed := s.now().Sub(s.lastFinished)
		if elapsed < cooldown {
			return cooldown - elapsed, false
		}
	}
	s.running = true
	return 0, true
}

func (s *Server) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	s.lastFinished = s.now()
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) cooldown() time.Duration {
	if s.Cooldown < 0 {
		return 0
	}
	if s.Cooldown == 0 {
		return DefaultCooldown
	}
	return s.Cooldown
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// BuildRunResponse converts a real runner.Result into the public demo API response.
// Every summary counter and timeline entry is derived solely from res.
func BuildRunResponse(preset string, seed int64, res *runner.Result, runStart, runEnd time.Time) RunResponse {
	ruleResults := make([]rules.Result, len(res.RuleResults))
	copy(ruleResults, res.RuleResults)

	var faults []plan.Fault
	if res.Plan != nil && len(res.Plan.Faults) > 0 {
		faults = make([]plan.Fault, len(res.Plan.Faults))
		copy(faults, res.Plan.Faults)
	} else {
		faults = []plan.Fault{}
	}

	state := json.RawMessage("null")
	if len(res.State) > 0 {
		state = make(json.RawMessage, len(res.State))
		copy(state, res.State)
	}

	return RunResponse{
		Preset:      preset,
		Seed:        seed,
		Passed:      res.Passed,
		Summary:     buildSummary(res),
		RuleResults: ruleResults,
		State:       state,
		Faults:      faults,
		Timeline:    buildTimeline(res, runStart, runEnd),
	}
}

func buildSummary(res *runner.Result) Summary {
	sum := Summary{
		EventsSent:      res.EventsSent,
		TotalDeliveries: len(res.Deliveries),
		UniqueEffects:   len(res.UniqueEffects),
		FailedRules:     len(rules.Failed(res.RuleResults)),
	}

	for _, rec := range res.Deliveries {
		if rec.Deduplicated {
			sum.DuplicateDeliveries++
		}
	}

	shipmentsByOrder := make(map[string]int)
	for _, rec := range res.UniqueEffects {
		switch rec.Effect {
		case sink.EffectShipment:
			sum.ShipmentCount++
			shipmentsByOrder[rec.OrderID]++
		case sink.EffectReceiptEmail:
			sum.ReceiptCount++
		}
	}
	for _, count := range shipmentsByOrder {
		if count > 1 {
			sum.DuplicateShipments += count - 1
		}
	}

	return sum
}

type sortableEvent struct {
	sortTime time.Time
	phase    int
	seq      int
	event    TimelineEvent
}

func buildTimeline(res *runner.Result, runStart, runEnd time.Time) []TimelineEvent {
	items := make([]sortableEvent, 0, len(res.SendResults)+len(res.Deliveries)+len(res.RuleResults))
	seq := 0
	lastTime := runStart.UTC().Truncate(time.Second)

	var schedule []plan.DeliveryStep
	if res.Plan != nil {
		schedule = res.Plan.Schedule
	}

	for i, dr := range res.SendResults {
		var step plan.DeliveryStep
		if i < len(schedule) {
			step = schedule[i]
		}
		for _, att := range dr.Attempts {
			sortTime := lastTime
			tsStr := ""
			if !att.SentAt.IsZero() {
				sortTime = att.SentAt.UTC()
				lastTime = sortTime
				if att.Timestamp != "" {
					tsStr = sortTime.Format(time.RFC3339Nano)
				}
			} else if parsed, err := parseAttemptTimestamp(att.Timestamp); err == nil {
				sortTime = parsed
				lastTime = parsed
				tsStr = parsed.Format(time.RFC3339)
			}
			items = append(items, sortableEvent{
				sortTime: sortTime,
				phase:    0,
				seq:      seq,
				event: TimelineEvent{
					Timestamp:       tsStr,
					Kind:            "webhook_attempt",
					EventID:         step.EventID,
					CopyIndex:       step.CopyIndex,
					ConcurrentGroup: step.ConcurrentGroup,
					Attempt:         att.Number,
					StatusCode:      att.StatusCode,
					DurationMS:      att.Duration.Milliseconds(),
					Message:         att.Err,
				},
			})
			seq++
		}
	}

	for _, rec := range res.Deliveries {
		ts := rec.ReceivedAt.UTC()
		if ts.After(lastTime) {
			lastTime = ts
		}
		dedup := rec.Deduplicated
		items = append(items, sortableEvent{
			sortTime: ts,
			phase:    1,
			seq:      seq,
			event: TimelineEvent{
				Timestamp:      ts.Format(time.RFC3339Nano),
				Kind:           "effect_delivery",
				Effect:         rec.Effect,
				OrderID:        rec.OrderID,
				IdempotencyKey: rec.IdempotencyKey,
				Deduplicated:   &dedup,
			},
		})
		seq++
	}

	ruleTime := runEnd.UTC()
	if ruleTime.Before(lastTime) {
		ruleTime = lastTime
	}
	ruleTS := ""
	if !ruleTime.IsZero() {
		ruleTS = ruleTime.Format(time.RFC3339Nano)
	}
	for _, r := range res.RuleResults {
		idx := r.RuleIndex
		passed := r.Passed
		items = append(items, sortableEvent{
			sortTime: ruleTime,
			phase:    2,
			seq:      seq,
			event: TimelineEvent{
				Timestamp: ruleTS,
				Kind:      "rule_result",
				RuleIndex: &idx,
				RuleType:  r.Type,
				Passed:    &passed,
				Message:   r.Message,
			},
		})
		seq++
	}

	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].sortTime.Equal(items[j].sortTime) {
			return items[i].sortTime.Before(items[j].sortTime)
		}
		if items[i].phase != items[j].phase {
			return items[i].phase < items[j].phase
		}
		return items[i].seq < items[j].seq
	})

	out := make([]TimelineEvent, len(items))
	for i, it := range items {
		out[i] = it.event
	}
	return out
}

func parseAttemptTimestamp(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, errors.New("empty attempt timestamp")
	}
	sec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(sec, 0).UTC(), nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
