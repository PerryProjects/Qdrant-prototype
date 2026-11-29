package qdrant_test

import (
	"context"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant/qdranttest"
)

// checkRecommendAndVectors runs the same expectations against the in-memory fake and against a real Qdrant, so
// the fake cannot drift from the real behaviour.
func checkRecommendAndVectors(t *testing.T, c *qdrant.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.EnsureCollection(ctx, 3); err != nil {
		t.Fatal(err)
	}
	a, b, far, old := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	err := c.UpsertBatch(ctx, []domain.VectorPoint{
		{ID: a, Vector: []float32{1, 0, 0}, Model: "m1", Owner: "u1"},
		{ID: b, Vector: []float32{0.9, 0.1, 0}, Model: "m1", Owner: "u1"},
		{ID: far, Vector: []float32{0, 1, 0}, Model: "m1", Owner: "u1"},
		{ID: old, Vector: []float32{1, 0, 0}, Model: "old-model", Owner: "u1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Stored vectors: the requested ones only, unknown IDs are absent. Cosine collections store normalised
	// vectors, so compare the direction.
	vecs, err := c.Vectors(ctx, []string{b, uuid.NewString()})
	if err != nil || len(vecs) != 1 {
		t.Fatalf("%v %v", vecs, err)
	}
	if got := vecs[b]; len(got) != 3 || cosine(got, []float32{0.9, 0.1, 0}) < 0.9999 {
		t.Fatalf("stored vector %v", got)
	}

	// Recommend: the nearest points without the example and without the other model's point.
	hits, err := c.Recommend(ctx, []string{a}, 10, scope())
	if err != nil || len(hits) != 2 || hits[0].ID != b || hits[1].ID != far {
		t.Fatalf("%+v %v", hits, err)
	}
	if hits[0].Score < hits[1].Score {
		t.Fatalf("scores must be descending: %+v", hits)
	}
	// Two examples: both are left out.
	hits, err = c.Recommend(ctx, []string{a, far}, 10, scope())
	if err != nil || len(hits) != 1 || hits[0].ID != b {
		t.Fatalf("%+v %v", hits, err)
	}
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i] * b[i])
		na += float64(a[i] * a[i])
		nb += float64(b[i] * b[i])
	}
	return dot / math.Sqrt(na*nb)
}

func TestRecommendAndVectorsWithTheFake(t *testing.T) {
	t.Parallel()
	f := qdranttest.New()
	defer f.Close()
	checkRecommendAndVectors(t, qdrant.New(config.Qdrant{URL: f.URL, Collection: "imgs"}))
}

func TestRecommendAndVectorsAgainstRealQdrant(t *testing.T) {
	t.Parallel()
	url, key := os.Getenv("TEST_QDRANT_URL"), os.Getenv("TEST_QDRANT_API_KEY")
	if url == "" {
		t.Skip("TEST_QDRANT_URL not set")
	}
	url = strings.TrimRight(url, "/")
	name := "it-" + uuid.NewString()[:8]
	t.Cleanup(func() { call(t, http.MethodDelete, url+"/collections/"+name, key) })
	checkRecommendAndVectors(t, qdrant.New(config.Qdrant{URL: url, Collection: name, APIKey: key}))
}
