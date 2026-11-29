package qdrant_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant/qdranttest"
)

func TestEnsureCollectionCreatesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(config.Qdrant{URL: f.URL, Collection: "imgs"})
	ctx := context.Background()

	if err := c.EnsureCollection(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureCollection(ctx, 4); err != nil {
		t.Fatalf("second call must succeed: %v", err)
	}
	creates := 0
	for _, r := range f.Requests {
		if r == "PUT /collections/imgs" {
			creates++
		}
	}
	if creates != 1 {
		t.Fatalf("collection created %d times, want 1; requests: %v", creates, f.Requests)
	}
}

func TestEnsureCollectionRejectsDimensionMismatch(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(config.Qdrant{URL: f.URL, Collection: "imgs"})
	if err := c.EnsureCollection(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	err := c.EnsureCollection(context.Background(), 8)
	if err == nil || !strings.Contains(err.Error(), "size=4") || !strings.Contains(err.Error(), "QDRANT_COLLECTION") {
		t.Fatalf("want actionable dimension mismatch error, got %v", err)
	}
}

// scope is the model and owner the test points are stored under.
func scope() domain.VectorScope { return domain.VectorScope{Model: "m1", Owner: "u1"} }

func TestUpsertAndSearchRankingAndModelFilter(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(config.Qdrant{URL: f.URL, Collection: "imgs"})
	ctx := context.Background()
	if err := c.EnsureCollection(ctx, 3); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(
		c.UpsertBatch(
			ctx,
			[]domain.VectorPoint{
				{ID: "00000000-0000-0000-0000-000000000001", Vector: []float32{1, 0, 0}, Model: "m1", Owner: "u1"},
			},
		),
	)
	must(
		c.UpsertBatch(
			ctx,
			[]domain.VectorPoint{
				{ID: "00000000-0000-0000-0000-000000000002", Vector: []float32{0.9, 0.1, 0}, Model: "m1", Owner: "u1"},
			},
		),
	)
	must(
		c.UpsertBatch(
			ctx,
			[]domain.VectorPoint{
				{ID: "00000000-0000-0000-0000-000000000003", Vector: []float32{0, 1, 0}, Model: "m1", Owner: "u1"},
			},
		),
	)
	must(
		c.UpsertBatch(
			ctx,
			[]domain.VectorPoint{
				{
					ID:     "00000000-0000-0000-0000-000000000004",
					Vector: []float32{1, 0, 0},
					Model:  "old-model",
					Owner:  "u1",
				},
				{ID: "00000000-0000-0000-0000-000000000005", Vector: []float32{1, 0, 0}, Model: "m1", Owner: "u2"},
			},
		),
	)

	hits, err := c.Search(ctx, []float32{1, 0, 0}, 2, scope())
	must(err)
	if len(hits) != 2 || hits[0].ID != "00000000-0000-0000-0000-000000000001" ||
		hits[1].ID != "00000000-0000-0000-0000-000000000002" {
		t.Fatalf("unexpected ranking: %+v", hits)
	}
	if hits[0].Score < hits[1].Score {
		t.Fatalf("scores must be descending: %+v", hits)
	}
	// Vectors of another model must never show up.
	all, err := c.Search(ctx, []float32{1, 0, 0}, 10, scope())
	must(err)
	for _, h := range all {
		if h.ID == "00000000-0000-0000-0000-000000000004" {
			t.Fatal("leaked a vector of another model")
		}
		if h.ID == "00000000-0000-0000-0000-000000000005" {
			t.Fatal("leaked a vector of another owner")
		}
	}
	// Upsert is idempotent per image ID.
	must(
		c.UpsertBatch(
			ctx,
			[]domain.VectorPoint{
				{ID: "00000000-0000-0000-0000-000000000001", Vector: []float32{0, 0, 1}, Model: "m1", Owner: "u1"},
			},
		),
	)
	if n := f.Points("imgs"); n != 5 {
		t.Fatalf("points = %d, want 5 (overwrite, not insert)", n)
	}
}

func TestErrorsAreSurfaced(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(config.Qdrant{URL: f.URL, Collection: "missing"})
	if _, err := c.Search(
		context.Background(),
		[]float32{1},
		1,
		scope(),
	); err == nil ||
		!strings.Contains(err.Error(), "404") {
		t.Fatalf("want HTTP 404 error, got %v", err)
	}
}

func TestUpsertBatchIsOneRequest(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(config.Qdrant{URL: f.URL, Collection: "imgs"})
	ctx := context.Background()
	if err := c.EnsureCollection(ctx, 2); err != nil {
		t.Fatal(err)
	}
	before := len(f.Requests)
	pts := []domain.VectorPoint{
		{ID: "00000000-0000-0000-0000-00000000000a", Vector: []float32{1, 0}, Model: "m"},
		{ID: "00000000-0000-0000-0000-00000000000b", Vector: []float32{0, 1}, Model: "m"},
		{ID: "00000000-0000-0000-0000-00000000000c", Vector: []float32{1, 1}, Model: "m"},
	}
	if err := c.UpsertBatch(ctx, pts); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Requests) - before; n != 1 || f.Points("imgs") != 3 {
		t.Fatalf("%d requests for 3 points, %d stored; want 1 request", n, f.Points("imgs"))
	}
	if err := c.UpsertBatch(ctx, nil); err != nil || len(f.Requests)-before != 1 {
		t.Fatalf("empty batch must be a no-op: %v", err)
	}
}

func TestEnsureCollectionToleratesAReplicaCreatingItFirst(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && gets.Add(1) == 1: // not there yet ...
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":{"error":"Not found"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/collections/imgs": // ... but another replica wins the race
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":{"error":"Wrong input: Collection already exists!"}}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"result":{"config":{"params":{"vectors":{"size":4,"distance":"Cosine"}}}}}`))
		default: // payload index
			_, _ = w.Write([]byte(`{"result":{"status":"completed"},"status":"ok"}`))
		}
	}))
	defer srv.Close()

	if err := qdrant.New(config.Qdrant{URL: srv.URL, Collection: "imgs"}).
		EnsureCollection(context.Background(), 4); err != nil {
		t.Fatalf("losing the creation race must not be an error: %v", err)
	}
	if err := qdrant.New(config.Qdrant{URL: srv.URL, Collection: "imgs"}).
		EnsureCollection(context.Background(), 8); err == nil {
		t.Fatal("a collection another replica created with a different size must still be rejected")
	}
}

func TestOutagesAreRecognisable(t *testing.T) {
	t.Parallel()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()
	ctx := context.Background()
	if _, err := qdrant.New(config.Qdrant{URL: down.URL, Collection: "c"}).
		Search(ctx, []float32{1}, 1, scope()); !errors.Is(
		err,
		qdrant.ErrUnavailable,
	) {
		t.Fatalf("HTTP 503 must read as unavailable, got %v", err)
	}
	if _, err := qdrant.New(config.Qdrant{URL: "http://127.0.0.1:1", Collection: "c"}).
		Search(ctx, []float32{1}, 1, scope()); !errors.Is(
		err,
		qdrant.ErrUnavailable,
	) {
		t.Fatalf("a refused connection must read as unavailable, got %v", err)
	}
	f := qdranttest.New()
	defer f.Close()
	if _, err := qdrant.New(config.Qdrant{URL: f.URL, Collection: "missing"}).
		Search(ctx, []float32{1}, 1, scope()); errors.Is(
		err,
		qdrant.ErrUnavailable,
	) {
		t.Fatalf("a 404 is a client error, not an outage: %v", err)
	}
}
