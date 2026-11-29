package qdrant_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
)

// Integration test against a real Qdrant (a local container or a Qdrant Cloud cluster):
//
//	TEST_QDRANT_URL=https://… TEST_QDRANT_API_KEY=… go test ./internal/infra/qdrant -run Real -v
//
// It only touches a collection it creates itself and deletes it afterwards.
func TestAgainstRealQdrant(t *testing.T) {
	t.Parallel()
	url, key := os.Getenv("TEST_QDRANT_URL"), os.Getenv("TEST_QDRANT_API_KEY")
	if url == "" {
		t.Skip("TEST_QDRANT_URL not set")
	}
	url = strings.TrimRight(url, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	name := "it-" + uuid.NewString()[:8]
	t.Cleanup(func() { call(t, http.MethodDelete, url+"/collections/"+name, key) })
	c := qdrant.New(config.Qdrant{URL: url, Collection: name, APIKey: key})

	if err := c.EnsureCollection(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureCollection(ctx, 3); err != nil {
		t.Fatalf("second call must succeed: %v", err)
	}
	if err := c.EnsureCollection(ctx, 5); err == nil {
		t.Fatal("a different vector size must be rejected")
	}

	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	points := []domain.VectorPoint{
		{ID: ids[0], Vector: []float32{1, 0, 0}, Model: "m1", Owner: "u1"},
		{ID: ids[1], Vector: []float32{0.9, 0.1, 0}, Model: "m1", Owner: "u1"},
		{ID: ids[2], Vector: []float32{0, 1, 0}, Model: "m1", Owner: "u1"},
		{ID: ids[3], Vector: []float32{1, 0, 0}, Model: "old-model", Owner: "u1"},
	}
	if err := c.UpsertBatch(ctx, points); err != nil {
		t.Fatal(err)
	}

	hits, err := c.Search(ctx, []float32{1, 0, 0}, 10, scope())
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || hits[0].ID != ids[0] || hits[1].ID != ids[1] || hits[2].ID != ids[2] {
		t.Fatalf("unexpected ranking (the old model's point must not appear): %+v", hits)
	}
	if hits[0].Score < hits[1].Score {
		t.Fatalf("scores must be descending: %+v", hits)
	}

	// Upserting the same ID overwrites instead of adding a point.
	if err = c.UpsertBatch(
		ctx,
		[]domain.VectorPoint{{ID: ids[0], Vector: []float32{0, 0, 1}, Model: "m1", Owner: "u1"}},
	); err != nil {
		t.Fatal(err)
	}
	var info struct {
		Result struct {
			PointsCount int `json:"points_count"`
		} `json:"result"`
	}
	if err = json.Unmarshal(call(t, http.MethodGet, url+"/collections/"+name, key), &info); err != nil {
		t.Fatal(err)
	}
	if info.Result.PointsCount != len(points) {
		t.Fatalf("points = %d, want %d", info.Result.PointsCount, len(points))
	}

	// A wrong key is an error, not an empty result.
	bad := qdrant.New(config.Qdrant{URL: url, Collection: name, APIKey: "wrong-key"})
	if _, err = bad.Search(ctx, []float32{1, 0, 0}, 1, scope()); err == nil {
		t.Fatal("a wrong API key must fail")
	}
}

// call sends one authenticated request and returns the body; failures are only logged so cleanup never hides a result.
func call(t *testing.T, method, url, key string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Api-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Logf("%s %s: %v", method, url, err)
		return nil
	}
	defer resp.Body.Close()
	var body json.RawMessage
	if err = json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Logf("%s %s: decoding the response: %v", method, url, err)
	}
	return body
}
