package qdrant_test

import (
	"context"
	"encoding/json"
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

// The template collection against a real Qdrant (same environment variables as above).
func TestTemplatesAgainstRealQdrant(t *testing.T) {
	t.Parallel()
	url, key := os.Getenv("TEST_QDRANT_URL"), os.Getenv("TEST_QDRANT_API_KEY")
	if url == "" {
		t.Skip("TEST_QDRANT_URL not set")
	}
	url = strings.TrimRight(url, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	name := "it-tpl-" + uuid.NewString()[:8]
	t.Cleanup(func() { call(t, http.MethodDelete, url+"/collections/"+name, key) })
	c := qdrant.New(config.Qdrant{URL: url, Collection: name, APIKey: key})

	if err := c.EnsureTemplateCollection(ctx, 3, 2); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureTemplateCollection(ctx, 3, 2); err != nil {
		t.Fatalf("second call must succeed: %v", err)
	}
	if err := c.EnsureTemplateCollection(ctx, 4, 2); err == nil {
		t.Fatal("a different text size must be rejected")
	}
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	err := c.UpsertTemplates(ctx, []domain.TemplatePoint{
		{ID: ids[0], Text: []float32{1, 0, 0}, Image: []float32{0, 1}, TextModel: "t", ImageModel: "i"},
		{ID: ids[1], Text: []float32{0.6, 0.8, 0}, Image: []float32{1, 0}, TextModel: "t", ImageModel: "i"},
		{ID: ids[2], Text: []float32{0.9, 0.1, 0}, TextModel: "t", ImageModel: "i"}, // no screenshot
	})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := c.SearchTemplates(ctx, qdrant.TemplateQuery{Text: []float32{1, 0, 0}, TextModel: "t", Limit: 5})
	if err != nil || len(hits) != 3 || hits[0].ID != ids[0] || hits[1].ID != ids[2] {
		t.Fatalf("text search: %+v %v", hits, err)
	}
	if hits, err = c.SearchTemplates(
		ctx,
		qdrant.TemplateQuery{Text: []float32{1, 0, 0}, TextModel: "other", Limit: 5},
	); err != nil ||
		len(hits) != 0 {
		t.Fatalf("another text model must find nothing: %+v %v", hits, err)
	}
	// Fused: ids[1] is second by text and first by image, ids[0] first by text and second by image.
	hits, err = c.SearchTemplates(ctx, qdrant.TemplateQuery{
		Text: []float32{0.7, 0.7, 0}, TextModel: "t", Image: []float32{1, 0}, ImageModel: "i", Limit: 5,
	})
	if err != nil || len(hits) != 3 || hits[0].ID != ids[1] {
		t.Fatalf("fused search: %+v %v", hits, err)
	}

	checkTemplateNeighbours(ctx, t, c, ids)
	checkTemplateFilters(ctx, t, c, ids)
}

// checkTemplateFilters checks the filter fields, facets and recommendations on the collection that
// TestTemplatesAgainstRealQdrant filled.
func checkTemplateFilters(ctx context.Context, t *testing.T, c *qdrant.Client, ids []string) {
	t.Helper()
	err := c.SetTemplatePayloads(ctx, []domain.TemplatePoint{
		{
			ID:         ids[0],
			TextModel:  "t",
			ImageModel: "i",
			Company:    "Shop",
			Categories: []string{"Mode", "Sale"},
			Year:       2024,
		},
		{ID: ids[1], TextModel: "t", ImageModel: "i", Company: "Shop", Categories: []string{"Mode"}, Year: 2022},
		{ID: ids[2], TextModel: "t", ImageModel: "i", Company: "Other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	search := func(f domain.TemplateFilter) []domain.VectorHit {
		t.Helper()
		hits, serr := c.SearchTemplates(ctx, qdrant.TemplateQuery{
			Text: []float32{1, 0, 0}, TextModel: "t", Image: []float32{1, 0}, ImageModel: "i", Limit: 5, Filter: f,
		})
		if serr != nil {
			t.Fatal(serr)
		}
		return hits
	}
	if hits := search(
		domain.TemplateFilter{Categories: []string{"Mode", "Sale"}},
	); len(hits) != 1 ||
		hits[0].ID != ids[0] {
		t.Fatalf("all categories must match: %+v", hits)
	}
	if hits := search(domain.TemplateFilter{Company: "Shop", YearTo: 2023}); len(hits) != 1 || hits[0].ID != ids[1] {
		t.Fatalf("sender and year: %+v", hits)
	}
	if hits, serr := c.SearchTemplates(ctx, qdrant.TemplateQuery{
		Image: []float32{1, 0}, ImageModel: "i", Limit: 5,
	}); serr != nil || len(hits) != 2 || hits[0].ID != ids[1] {
		t.Fatalf("by screenshot only (ids[2] has none): %+v %v", hits, serr)
	}
	f, err := c.TemplateFacets(ctx, "t")
	if err != nil || len(f.Categories) != 2 || f.Categories[0] != (domain.FacetValue{Value: "Mode", Count: 2}) ||
		len(f.Companies) != 2 || len(f.Years) != 2 || f.Years[0].Value != "2024" {
		t.Fatalf("facets: %+v %v", f, err)
	}
	rec, err := c.RecommendTemplates(ctx, []string{ids[0]}, "t", "i", 5)
	if err != nil || len(rec) != 2 || rec[0].ID == ids[0] || rec[1].ID == ids[0] {
		t.Fatalf("recommendations leave out the example: %+v %v", rec, err)
	}
}

// checkTemplateNeighbours checks the vector reads of the template collection that TestTemplatesAgainstRealQdrant
// filled.
func checkTemplateNeighbours(ctx context.Context, t *testing.T, c *qdrant.Client, ids []string) {
	t.Helper()
	pts, err := c.TemplatePoints(ctx, []string{ids[0], ids[2], uuid.NewString()})
	if err != nil || len(pts) != 2 || len(pts[ids[0]].Image) != 2 || pts[ids[2]].Image != nil {
		t.Fatalf("points: %+v %v", pts, err)
	}
	all, err := c.AllTemplatePoints(ctx, "t")
	if err != nil || len(all) != 3 {
		t.Fatalf("all points: %+v %v", all, err)
	}
	src := pts[ids[0]]
	src.TextModel, src.ImageModel = "t", "i"
	near, err := c.TemplateNeighbours(ctx, src, 1) // depth 1: each leg finds one, the other cosine is filled in
	if err != nil || len(near) != 2 {
		t.Fatalf("neighbours: %+v %v", near, err)
	}
	for _, m := range near {
		switch m.ID {
		case ids[1]: // second by text (0.6), first by screenshot (0)
			if math.Abs(float64(m.Text)-0.6) > 1e-3 || !m.HasImage {
				t.Fatalf("%+v", m)
			}
		case ids[2]: // first by text, no screenshot
			if m.Text < 0.99 || m.HasImage {
				t.Fatalf("%+v", m)
			}
		default:
			t.Fatalf("the template itself must not be its neighbour: %+v", near)
		}
	}
}
