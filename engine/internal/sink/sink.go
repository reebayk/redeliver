package sink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	EffectShipment     = "shipment"
	EffectReceiptEmail = "receipt_email"
)

// Record represents a side effect received by the sink.
type Record struct {
	Effect         string    `json:"effect"`
	OrderID        string    `json:"order_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	ReceivedAt     time.Time `json:"received_at"`
	Deduplicated   bool      `json:"deduplicated"`
}

type effectPayload struct {
	OrderID string `json:"order_id"`
}

type dedupKey struct {
	effect string
	key    string
}

// Server listens for POST /effects/{shipment|receipt_email} and deduplicates by (effect, Idempotency-Key).
type Server struct {
	// AllowMissingKey lets downstream apps that omit Idempotency-Key (such as the
	// deliberately buggy store mode) record effects without deduplication instead of
	// returning HTTP 400. Defaults to false for strict sink validation.
	AllowMissingKey bool

	mu         sync.Mutex
	seen       map[dedupKey]string
	deliveries []Record
	unique     []Record

	crashArmed    bool
	crashInFlight bool
	crashDone     chan struct{}
	crashEffect   string
	crashOrderID  string
	crashWhen     string
	crashFired    bool
	crashErr      error
	crashTrigger  func() error

	listener   net.Listener
	httpServer *http.Server
	serveDone  chan struct{}
}

// NewServer creates an unstarted sink server. Call Start to bind and serve.
func NewServer() *Server {
	s := &Server{
		seen: make(map[dedupKey]string),
	}
	s.httpServer = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

// Handler returns the HTTP handler for tests or embedding.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/effects/", s.handleEffect)
	return mux
}

// Start binds addr (host:port) and serves HTTP requests in the background.
func (s *Server) Start(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen sink on %q: %w", addr, err)
	}
	s.listener = ln
	done := make(chan struct{})
	s.serveDone = done
	go func() {
		defer close(done)
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// Server stops cleanly on Close; unexpected runtime errors surface to callers via failed HTTP calls.
		}
	}()
	return nil
}

// Addr returns the bound TCP address, or empty string if not started.
func (s *Server) Addr() string {
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Close gracefully shuts down the HTTP server.
func (s *Server) Close(ctx context.Context) error {
	if s.httpServer == nil {
		return nil
	}
	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown sink: %w", err)
	}
	if s.serveDone != nil {
		select {
		case <-s.serveDone:
		case <-ctx.Done():
			return fmt.Errorf("wait sink shutdown: %w", ctx.Err())
		}
	}
	return nil
}

// Reset clears recorded deliveries, seen idempotency keys, and crash state.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = make(map[dedupKey]string)
	s.deliveries = nil
	s.unique = nil
	s.crashArmed = false
	s.crashInFlight = false
	s.crashDone = nil
	s.crashEffect = ""
	s.crashOrderID = ""
	s.crashWhen = ""
	s.crashFired = false
	s.crashErr = nil
	s.crashTrigger = nil
}

// ArmCrash arms a one-shot crash trigger matching (effect, orderID) either "before"
// or "after" recording the effect. When triggered, the sink runs trigger() and aborts
// the HTTP connection without sending an HTTP 200 response.
func (s *Server) ArmCrash(effect, orderID, when string, trigger func() error) error {
	if effect != EffectShipment && effect != EffectReceiptEmail {
		return fmt.Errorf("invalid crash effect %q", effect)
	}
	if strings.TrimSpace(orderID) == "" {
		return errors.New("crash order_id is empty")
	}
	if when != "before" && when != "after" {
		return fmt.Errorf("invalid crash phase %q (expected \"before\" or \"after\")", when)
	}
	if trigger == nil {
		return errors.New("crash trigger is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.crashArmed = true
	s.crashInFlight = false
	s.crashDone = nil
	s.crashEffect = effect
	s.crashOrderID = orderID
	s.crashWhen = when
	s.crashFired = false
	s.crashErr = nil
	s.crashTrigger = trigger
	return nil
}

// CrashStatus reports whether the armed crash trigger has fired and any error it returned.
func (s *Server) CrashStatus() (fired bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.crashFired, s.crashErr
}

// WaitCrashDone blocks if a crash trigger is currently executing, then returns whether
// it fired and any error it returned.
func (s *Server) WaitCrashDone(ctx context.Context) (fired bool, err error) {
	s.mu.Lock()
	if s.crashInFlight && s.crashDone != nil {
		done := s.crashDone
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		s.mu.Lock()
	}
	fired, err = s.crashFired, s.crashErr
	s.mu.Unlock()
	return fired, err
}

// Deliveries returns a copy of every HTTP request recorded (including duplicates).
func (s *Server) Deliveries() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.deliveries))
	copy(out, s.deliveries)
	return out
}

// UniqueEffects returns a copy of unique side effects after Idempotency-Key deduplication.
func (s *Server) UniqueEffects() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.unique))
	copy(out, s.unique)
	return out
}

func (s *Server) handleEffect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	effect := strings.TrimPrefix(r.URL.Path, "/effects/")
	if effect != EffectShipment && effect != EffectReceiptEmail {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown effect"})
		return
	}

	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" && !s.AllowMissingKey {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing Idempotency-Key header"})
		return
	}

	var payload effectPayload
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
	if err := dec.Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(payload.OrderID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing order_id"})
		return
	}

	s.mu.Lock()
	var (
		fireCrash bool
		trigger   func() error
		doneCh    chan struct{}
	)
	if s.crashArmed && s.crashEffect == effect && s.crashOrderID == payload.OrderID && s.crashWhen == "before" {
		s.crashArmed = false
		s.crashInFlight = true
		doneCh = make(chan struct{})
		s.crashDone = doneCh
		fireCrash = true
		trigger = s.crashTrigger
		s.mu.Unlock()
		var err error
		if trigger != nil {
			err = trigger()
		}
		s.mu.Lock()
		s.crashErr = err
		s.crashFired = true
		s.crashInFlight = false
		close(doneCh)
		s.mu.Unlock()
		abortConn(w)
		return
	}

	var dup bool
	if key != "" {
		dk := dedupKey{effect: effect, key: key}
		var prevOrderID string
		prevOrderID, dup = s.seen[dk]
		if dup && prevOrderID != payload.OrderID {
			s.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "Idempotency-Key reused for a different order_id",
			})
			return
		}
		if !dup {
			s.seen[dk] = payload.OrderID
		}
	}
	rec := Record{
		Effect:         effect,
		OrderID:        payload.OrderID,
		IdempotencyKey: key,
		ReceivedAt:     time.Now().UTC(),
		Deduplicated:   dup,
	}
	s.deliveries = append(s.deliveries, rec)
	if !dup {
		s.unique = append(s.unique, rec)
	}
	if s.crashArmed && s.crashEffect == effect && s.crashOrderID == payload.OrderID && s.crashWhen == "after" {
		s.crashArmed = false
		s.crashInFlight = true
		doneCh = make(chan struct{})
		s.crashDone = doneCh
		fireCrash = true
		trigger = s.crashTrigger
	}
	s.mu.Unlock()

	if fireCrash {
		var err error
		if trigger != nil {
			err = trigger()
		}
		s.mu.Lock()
		s.crashErr = err
		s.crashFired = true
		s.crashInFlight = false
		close(doneCh)
		s.mu.Unlock()
		abortConn(w)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"deduplicated": dup,
	})
}

func abortConn(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
