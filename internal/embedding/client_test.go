package embedding_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/embedding"
)

func TestClient(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"m","dim":2,"device":"cpu"}`))
	})
	mux.HandleFunc("POST /embed/text", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"text":"hallo"`) || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", 400)
			return
		}
		_, _ = w.Write([]byte(`{"model":"m","dim":2,"embedding":[0.6,0.8]}`))
	})
	mux.HandleFunc("POST /embed/image", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch string(b) {
		case "good":
			_, _ = w.Write([]byte(`{"model":"m","dim":2,"embedding":[1,0]}`))
		case "bad":
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"error":"cannot decode image"}`))
		case "huge":
			w.WriteHeader(413)
		case "short":
			_, _ = w.Write([]byte(`{"model":"m","dim":3,"embedding":[1,0]}`))
		default:
			w.WriteHeader(500)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := embedding.New(srv.URL)
	ctx := context.Background()

	info, err := c.Info(ctx)
	if err != nil || info.Model != "m" || info.Dim != 2 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	r, err := c.EmbedText(ctx, "hallo")
	if err != nil || len(r.Embedding) != 2 || r.Model != "m" {
		t.Fatalf("text = %+v, %v", r, err)
	}
	if r, err = c.EmbedImage(ctx, []byte("good")); err != nil || r.Embedding[0] != 1 {
		t.Fatalf("image = %+v, %v", r, err)
	}
	// 422 is a permanent input error, other failures are not.
	if _, err = c.EmbedImage(ctx, []byte("bad")); !errors.Is(err, embedding.ErrInvalidInput) || !strings.Contains(err.Error(), "cannot decode image") {
		t.Fatalf("want ErrInvalidInput with message, got %v", err)
	}
	if _, err = c.EmbedImage(ctx, []byte("huge")); !errors.Is(err, embedding.ErrInvalidInput) {
		t.Fatalf("413 (image too large) is permanent, got %v", err)
	}
	if _, err = c.EmbedImage(ctx, []byte("boom")); err == nil || errors.Is(err, embedding.ErrInvalidInput) {
		t.Fatalf("500 must be a transient (non-invalid-input) error, got %v", err)
	}
	if _, err = c.EmbedImage(ctx, []byte("short")); err == nil {
		t.Fatal("dimension/length mismatch must be rejected")
	}
}
