// Package translate turns a search query into English with the translation service of this repository
// (translator/server.py: Marian on the CPU behind a language detector). The embedding model understands German, but
// English queries rank noticeably better (README, "Search quality"), so the search sends the English text to the
// sidecar when a translator is configured.
//
// The service returns text that is not German unchanged, so callers need no language detection of their own. The
// translator is a helper, not a dependency: callers fall back to the original query on any error. After a failed
// call the client refuses new ones for a short cooldown, so a service that is down does not add its timeout to
// every search.
package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/outage"
)

// ErrUnavailable means the service could not be reached (or is cooling down after a failure).
var ErrUnavailable = domain.ClassError("translate: translation service unavailable", domain.ErrBackendDown)

const (
	maxOutputRunes = 200 // a longer answer is not a translation of a search query
	maxErrorBody   = 200
	maxResponse    = 1 << 20

	// DefaultCooldown is how long the client refuses calls after a failure.
	DefaultCooldown = 30 * time.Second
)

// Client talks to one translation service.
type Client struct {
	base      string
	http      *http.Client
	cooldown  time.Duration
	downUntil atomic.Int64 // unix nanoseconds
	now       func() time.Time
}

// Option configures New.
type Option func(*Client)

// WithCooldown sets how long calls are refused after a failure (default DefaultCooldown).
func WithCooldown(d time.Duration) Option { return func(c *Client) { c.cooldown = d } }

// New creates a client for the service at baseURL. timeout bounds one translation.
func New(baseURL string, timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		base:     strings.TrimRight(baseURL, "/"),
		http:     &http.Client{Timeout: timeout},
		cooldown: DefaultCooldown,
		now:      time.Now,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Translate returns the English version of text; text that is not German comes back unchanged. The error wraps
// ErrUnavailable when the service cannot be reached or fails.
func (c *Client) Translate(ctx context.Context, text string) (string, error) {
	if c.now().UnixNano() < c.downUntil.Load() {
		return "", ErrUnavailable
	}
	reqBody, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/translate", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if outage.Connectivity(err) || errors.Is(err, context.DeadlineExceeded) {
			return "", c.fail(err)
		}
		return "", fmt.Errorf("translate: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return "", c.fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := string(data)
		if len(msg) > maxErrorBody {
			msg = msg[:maxErrorBody]
		}
		return "", c.fail(fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg))
	}
	var out struct {
		Translation string `json:"translation"`
	}
	if err = json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("translate: unusable answer: %.80s", data)
	}
	result := strings.TrimSpace(out.Translation)
	if result == "" || utf8.RuneCountInString(result) > maxOutputRunes {
		return "", fmt.Errorf("translate: unusable answer %q", out.Translation)
	}
	return result, nil
}

// fail starts the cooldown and returns an error that wraps ErrUnavailable.
func (c *Client) fail(err error) error {
	c.downUntil.Store(c.now().Add(c.cooldown).UnixNano())
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}
