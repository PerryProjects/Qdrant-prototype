package translate_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/infra/translate"
)

// service answers POST /translate with the given status and translation and records the last request body.
func service(
	t *testing.T,
	status int,
	translation string,
	calls *atomic.Int32,
	last *map[string]string,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if r.URL.Path != "/translate" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if last != nil {
			_ = json.NewDecoder(r.Body).Decode(last)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"translation": translation, "language": "de"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTranslateSendsTheQuery(t *testing.T) {
	t.Parallel()
	var req map[string]string
	srv := service(t, http.StatusOK, "  dog on the beach ", nil, &req)
	got, err := translate.New(srv.URL+"/", time.Second).Translate(context.Background(), "Hund am Strand")
	if err != nil || got != "dog on the beach" || req["text"] != "Hund am Strand" {
		t.Fatalf("%q %v %v", got, err, req)
	}
}

func TestAnUnusableAnswerIsRejected(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "   ", strings.Repeat("a", 201)} {
		srv := service(t, http.StatusOK, bad, nil, nil)
		if got, err := translate.New(srv.URL, time.Second).Translate(context.Background(), "x"); err == nil {
			t.Errorf("%q must be rejected, got %q", bad, got)
		}
	}
	notJSON := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("oops")) }),
	)
	t.Cleanup(notJSON.Close)
	if got, err := translate.New(notJSON.URL, time.Second).Translate(context.Background(), "x"); err == nil {
		t.Errorf("a body that is not JSON must be rejected, got %q", got)
	}
}

func TestAFailureStartsACooldown(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := service(t, http.StatusInternalServerError, "", &calls, nil)
	c := translate.New(srv.URL, time.Second, translate.WithCooldown(time.Hour))
	if _, err := c.Translate(context.Background(), "Hund"); !errors.Is(err, translate.ErrUnavailable) {
		t.Fatalf("a failing service must be unavailable: %v", err)
	}
	if _, err := c.Translate(context.Background(), "Hund"); !errors.Is(err, translate.ErrUnavailable) ||
		calls.Load() != 1 {
		t.Fatalf("the second call must not reach the service: %v, %d calls", err, calls.Load())
	}
}

func TestACooldownEnds(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := service(t, http.StatusServiceUnavailable, "", &calls, nil)
	c := translate.New(srv.URL, time.Second, translate.WithCooldown(20*time.Millisecond))
	_, _ = c.Translate(context.Background(), "a")
	time.Sleep(60 * time.Millisecond)
	_, _ = c.Translate(context.Background(), "a")
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestATimeoutAndAnUnreachableServiceAreUnavailable(t *testing.T) {
	t.Parallel()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server only notices a closed connection once the body is read
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(slow.Close)
	slowClient := translate.New(slow.URL, 30*time.Millisecond)
	if _, err := slowClient.Translate(context.Background(), "x"); !errors.Is(err, translate.ErrUnavailable) {
		t.Errorf("timeout: %v", err)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	url := gone.URL
	gone.Close()
	if _, err := translate.New(url, time.Second).
		Translate(context.Background(), "x"); !errors.Is(
		err,
		translate.ErrUnavailable,
	) {
		t.Errorf("unreachable: %v", err)
	}
}
