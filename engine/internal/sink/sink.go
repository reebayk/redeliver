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

	listener   net.Listener
	httpServer *http.Server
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
	go func() {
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
	return nil
}

// Reset clears recorded deliveries and seen idempotency keys.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = make(map[dedupKey]string)
	s.deliveries = nil
	s.unique = nil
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
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"deduplicated": dup,
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
