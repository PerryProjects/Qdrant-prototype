package qdrant_test

import (
	"context"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/qdrant/qdranttest"
)

func TestEnsureCollectionCreatesAndIsIdempotent(t *testing.T) {
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(f.URL, "imgs", "")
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
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(f.URL, "imgs", "")
	if err := c.EnsureCollection(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	err := c.EnsureCollection(context.Background(), 8)
	if err == nil || !strings.Contains(err.Error(), "size=4") || !strings.Contains(err.Error(), "QDRANT_COLLECTION") {
		t.Fatalf("want actionable dimension mismatch error, got %v", err)
	}
}

func TestUpsertAndSearchRankingAndModelFilter(t *testing.T) {
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(f.URL, "imgs", "")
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
	must(c.Upsert(ctx, "00000000-0000-0000-0000-000000000001", []float32{1, 0, 0}, "m1"))
	must(c.Upsert(ctx, "00000000-0000-0000-0000-000000000002", []float32{0.9, 0.1, 0}, "m1"))
	must(c.Upsert(ctx, "00000000-0000-0000-0000-000000000003", []float32{0, 1, 0}, "m1"))
	must(c.Upsert(ctx, "00000000-0000-0000-0000-000000000004", []float32{1, 0, 0}, "old-model"))

	hits, err := c.Search(ctx, []float32{1, 0, 0}, 2, "m1")
	must(err)
	if len(hits) != 2 || hits[0].ID != "00000000-0000-0000-0000-000000000001" || hits[1].ID != "00000000-0000-0000-0000-000000000002" {
		t.Fatalf("unexpected ranking: %+v", hits)
	}
	if hits[0].Payload.Model != "m1" || hits[0].Payload.ImageID != hits[0].ID || hits[0].Score < hits[1].Score {
		t.Fatalf("payload/score wrong: %+v", hits)
	}
	// Vectors of another model must never show up.
	all, err := c.Search(ctx, []float32{1, 0, 0}, 10, "m1")
	must(err)
	for _, h := range all {
		if h.Payload.Model != "m1" {
			t.Fatalf("leaked vector of model %q", h.Payload.Model)
		}
	}
	// Upsert is idempotent per image ID.
	must(c.Upsert(ctx, "00000000-0000-0000-0000-000000000001", []float32{0, 0, 1}, "m1"))
	if n := f.Points("imgs"); n != 4 {
		t.Fatalf("points = %d, want 4 (overwrite, not insert)", n)
	}
}

func TestErrorsAreSurfaced(t *testing.T) {
	f := qdranttest.New()
	defer f.Close()
	c := qdrant.New(f.URL, "missing", "")
	if _, err := c.Search(context.Background(), []float32{1}, 1, "m"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want HTTP 404 error, got %v", err)
	}
}
