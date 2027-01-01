package provider

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	DefaultMaxAttempts = 5
	DefaultBaseBackoff = 50 * time.Millisecond
)

// Sign computes the store webhook header value:
// sha256=HMAC-SHA256(secret, timestamp + "." + rawBody).
func Sign(secret, timestamp string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Attempt records one HTTP delivery attempt for logging and future reports.
type Attempt struct {
	Number     int           `json:"number"`
	Timestamp  string        `json:"timestamp"`
	SentAt     time.Time     `json:"sent_at,omitzero"`
	StatusCode int           `json:"status_code,omitempty"`
	Duration   time.Duration `json:"duration"`
	Err        string        `json:"error,omitempty"`
}

// DeliveryResult summarizes the outcome of sending a single webhook event.
type DeliveryResult struct {
	Attempts   []Attempt `json:"attempts"`
	StatusCode int       `json:"status_code"`
}

// Client delivers signed webhook payloads with exponential backoff retries.
type Client struct {
	Target      string
	Secret      string
	HTTPClient  *http.Client
	MaxAttempts int
	BaseBackoff time.Duration
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

// Send posts rawBody to c.Target, re-signing every attempt with a fresh UTC timestamp.
// It retries network errors, HTTP 429, and HTTP 5xx responses up to MaxAttempts.
func (c *Client) Send(ctx context.Context, rawBody []byte) (DeliveryResult, error) {
	if c.Target == "" {
		return DeliveryResult{}, fmt.Errorf("provider target URL is empty")
	}
	if c.Secret == "" {
		return DeliveryResult{}, fmt.Errorf("provider webhook secret is empty")
	}

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	maxAttempts := c.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	baseBackoff := c.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = DefaultBaseBackoff
	}
	nowFn := c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := c.Sleep
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}

	var result DeliveryResult
	var lastErr error

	for attemptNum := 1; attemptNum <= maxAttempts; attemptNum++ {
		sentAt := nowFn().UTC()
		ts := strconv.FormatInt(sentAt.Unix(), 10)
		sig := Sign(c.Secret, ts, rawBody)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Target, bytes.NewReader(rawBody))
		if err != nil {
			return result, fmt.Errorf("build webhook request (attempt %d): %w", attemptNum, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Timestamp", ts)
		req.Header.Set("X-Signature", sig)

		start := time.Now()
		resp, err := httpClient.Do(req)
		elapsed := time.Since(start)

		rec := Attempt{
			Number:    attemptNum,
			Timestamp: ts,
			SentAt:    sentAt,
			Duration:  elapsed,
		}

		if err != nil {
			rec.Err = err.Error()
			result.Attempts = append(result.Attempts, rec)
			lastErr = fmt.Errorf("webhook request attempt %d failed: %w", attemptNum, err)
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()

			rec.StatusCode = resp.StatusCode
			result.Attempts = append(result.Attempts, rec)
			result.StatusCode = resp.StatusCode

			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return result, nil
			}
			lastErr = fmt.Errorf("webhook delivery attempt %d returned HTTP %d", attemptNum, resp.StatusCode)
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				return result, lastErr
			}
		}

		if attemptNum < maxAttempts {
			delay := baseBackoff << (attemptNum - 1)
			if err := sleepFn(ctx, delay); err != nil {
				return result, fmt.Errorf("webhook retry backoff interrupted after attempt %d: %w", attemptNum, err)
			}
		}
	}

	return result, fmt.Errorf("webhook delivery failed after %d attempts: %w", maxAttempts, lastErr)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
