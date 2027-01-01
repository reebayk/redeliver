package demo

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

	"github.com/reebayk/redeliver/engine/internal/sink"
)

const (
	idleSinkMaxBodyBytes = 64 * 1024
	idleRestoreTimeout   = 1 * time.Second
	idleRestoreInterval  = 20 * time.Millisecond
)

type idleEffectPayload struct {
	OrderID string `json:"order_id"`
}

// IdleSink serves a stateless local HTTP listener on a Redeliver sink address
// so storefront checkout ("Pay now") succeeds when no experiment is running.
// It records no state and yields the TCP port to runner.RunPlan during experiments.
type IdleSink struct {
	addr string

	mu        sync.Mutex
	closed    bool
	listening bool
	boundAddr string
	srv       *http.Server
	done      chan struct{}
}

// NewIdleSink creates an unstarted IdleSink for addr (for example "0.0.0.0:4400").
func NewIdleSink(addr string) *IdleSink {
	return &IdleSink{addr: addr}
}

// Handler returns the stateless HTTP handler for idle effect notifications.
func (s *IdleSink) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/effects/", s.handleEffect)
	return mux
}

func (s *IdleSink) handleEffect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	effect := strings.TrimPrefix(r.URL.Path, "/effects/")
	if effect != sink.EffectShipment && effect != sink.EffectReceiptEmail {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown effect"})
		return
	}

	var payload idleEffectPayload
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, idleSinkMaxBodyBytes))
	if err := dec.Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(payload.OrderID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing order_id"})
		return
	}

	// Acknowledge without storing or fabricating any experiment delivery state.
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "idle": true})
}

// Start binds the TCP address and begins serving in the background.
// Calling Start when already listening is a no-op.
func (s *IdleSink) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("idle sink is closed")
	}
	if s.listening {
		return nil
	}
	return s.startLocked()
}

func (s *IdleSink) startLocked() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen idle sink on %q: %w", s.addr, err)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
	}
	done := make(chan struct{})
	s.srv = srv
	s.done = done
	s.boundAddr = ln.Addr().String()
	s.listening = true

	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// Listener exits cleanly on shutdown; unexpected errors surface on next bind.
		}
	}()
	return nil
}

// Addr returns the bound TCP address, or the configured address if not started.
func (s *IdleSink) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.boundAddr != "" {
		return s.boundAddr
	}
	return s.addr
}

// IsListening reports whether the idle listener is currently accepting connections.
func (s *IdleSink) IsListening() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listening
}

// stop releases the TCP port and waits until the Serve goroutine has exited.
func (s *IdleSink) stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.listening {
		s.mu.Unlock()
		return nil
	}
	srv := s.srv
	done := s.done
	s.srv = nil
	s.done = nil
	s.listening = false
	s.mu.Unlock()

	err := srv.Shutdown(ctx)
	if err != nil {
		_ = srv.Close()
	}
	<-done
	if err != nil {
		return fmt.Errorf("shutdown idle sink %q: %w", s.addr, err)
	}
	return nil
}

// Close permanently stops the idle listener so subsequent WithPaused calls will not restart it.
func (s *IdleSink) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return s.stop(ctx)
}

// WithPaused stops the idle listener, executes fn while the port is free, and restores
// the idle listener afterward unless Close has been called.
// If fn fails, fn's error is returned; restoreErr is non-nil only if rebinding failed.
func (s *IdleSink) WithPaused(stopCtx context.Context, fn func() error) (runErr error, restoreErr error) {
	if err := s.stop(stopCtx); err != nil {
		return fmt.Errorf("pause idle sink: %w", err), nil
	}
	defer func() {
		deadline := time.Now().Add(idleRestoreTimeout)
		for {
			s.mu.Lock()
			if s.closed || s.listening {
				s.mu.Unlock()
				return
			}
			err := s.startLocked()
			s.mu.Unlock()
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				restoreErr = fmt.Errorf("restore idle sink: %w", err)
				return
			}
			time.Sleep(idleRestoreInterval)
		}
	}()
	return fn(), nil
}
