package qdrant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

// The template collection has two named vectors per point: the text of the e-mail (a multilingual text model) and its
// screenshot (the image model). The payload names both models, so a search never mixes vectors of different models.
const (
	vectorText        = "text"
	vectorImage       = "image"
	payloadTextModel  = "text_model"
	payloadImageModel = "image_model"
	payloadCompany    = "company"
	payloadCategories = "categories"
	payloadYear       = "year"
)

// TemplateQuery is a template search: the query embedded by the text model (nil = by screenshot only) and, for a
// search that also looks at the screenshots, by the image model (nil = text only).
type TemplateQuery struct {
	Text       []float32
	TextModel  string
	Image      []float32
	ImageModel string
	Limit      int
	Filter     domain.TemplateFilter
}

// templateFilter restricts a search leg to the vectors of a model and to the filter's fields.
func templateFilter(modelKey, model string, f domain.TemplateFilter) map[string]any {
	pairs := []string{modelKey, model}
	for _, c := range f.Categories {
		pairs = append(pairs, payloadCategories, c)
	}
	if f.Company != "" {
		pairs = append(pairs, payloadCompany, f.Company)
	}
	out := matching(pairs...)
	if f.YearFrom > 0 || f.YearTo > 0 {
		r := map[string]any{}
		if f.YearFrom > 0 {
			r["gte"] = f.YearFrom
		}
		if f.YearTo > 0 {
			r["lte"] = f.YearTo
		}
		out["must"] = append(out["must"].([]map[string]any), //nolint:forcetypeassert,errcheck // built by matching
			map[string]any{fieldKey: payloadYear, "range": r})
	}
	return out
}

func templatePayload(p domain.TemplatePoint) map[string]any {
	out := map[string]any{
		payloadTextModel: p.TextModel, payloadImageModel: p.ImageModel, payloadCompany: p.Company,
		payloadCategories: nonNilStrings(p.Categories),
	}
	if p.Year > 0 {
		out[payloadYear] = p.Year
	}
	return out
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// EnsureTemplateCollection creates the template collection with its two named vectors, or checks their sizes.
func (c *Client) EnsureTemplateCollection(ctx context.Context, textDim, imageDim int) error {
	want := map[string]int{vectorText: textDim, vectorImage: imageDim}
	var info struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors map[string]struct {
						Size     int    `json:"size"`
						Distance string `json:"distance"`
					} `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	err := c.do(ctx, http.MethodGet, c.path(""), nil, &info)
	var ae *apiError
	switch {
	case err == nil:
		for name, size := range want {
			v, ok := info.Result.Config.Params.Vectors[name]
			if !ok || v.Size != size || !strings.EqualFold(v.Distance, "Cosine") {
				return fmt.Errorf("qdrant: collection %q: vector %q is %+v, the models need size %d (Cosine); "+
					"use a new collection name and index again", c.collection, name, v, size)
			}
		}
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		vectors := map[string]any{}
		for name, size := range want {
			vectors[name] = map[string]any{"size": size, "distance": "Cosine", "datatype": "float16"}
		}
		err = c.do(ctx, http.MethodPut, c.path(""), map[string]any{"vectors": vectors}, nil)
		if conflict := errors.As(err, &ae) && ae.Status == http.StatusConflict; err != nil && !conflict {
			return fmt.Errorf("creating collection: %w", err)
		}
	default:
		return err
	}
	for field, schema := range map[string]string{
		payloadTextModel: schemaKeyword, payloadImageModel: schemaKeyword, payloadCompany: schemaKeyword,
		payloadCategories: schemaKeyword, payloadYear: "integer",
	} {
		if err = c.createIndex(ctx, field, schema); err != nil {
			return err
		}
	}
	return nil
}

// UpsertTemplates stores the vectors of the templates. A point without an image vector is stored with its text vector
// only (the screenshot could not be read); text-only searches still find it.
func (c *Client) UpsertTemplates(ctx context.Context, points []domain.TemplatePoint) error {
	if len(points) == 0 {
		return nil
	}
	pts := make([]map[string]any, len(points))
	for i, p := range points {
		vectors := map[string]any{vectorText: p.Text}
		if p.Image != nil {
			vectors[vectorImage] = p.Image
		}
		pts[i] = map[string]any{"id": p.ID, "vector": vectors, fieldPayload: templatePayload(p)}
	}
	return c.do(ctx, http.MethodPut, c.path("/points?wait=true"), map[string]any{fieldPoints: pts}, nil)
}

// SearchTemplates finds templates by text, or by text and screenshot: then both lists are merged by reciprocal rank
// fusion, so the score of a hit is a fused rank score, not a cosine.
func (c *Client) SearchTemplates(ctx context.Context, q TemplateQuery) ([]domain.VectorHit, error) {
	text := queryRequest{
		Query:  q.Text,
		Using:  vectorText,
		Limit:  q.Limit,
		Filter: templateFilter(payloadTextModel, q.TextModel, q.Filter),
	}
	image := queryRequest{
		Query: q.Image, Using: vectorImage, Limit: q.Limit,
		Filter: templateFilter(payloadImageModel, q.ImageModel, q.Filter),
	}
	switch {
	case q.Image == nil:
		return c.run(ctx, text)
	case q.Text == nil:
		return c.run(ctx, image)
	}
	// Each list is longer than the result, so that an e-mail ranked well by only one of them can still make it.
	text.Limit = max(q.Limit*fusionDepth, minFusionDepth)
	image.Limit = text.Limit
	return c.run(ctx, queryRequest{
		Prefetch: []queryRequest{text, image}, Query: map[string]any{"fusion": "rrf"}, Limit: q.Limit,
	})
}

const (
	fusionDepth    = 4 // each list of a fused search is this many times the result
	minFusionDepth = 50
)

type namedVectors struct {
	Text  []float32 `json:"text"`
	Image []float32 `json:"image"`
}

// TemplatePoints returns the stored vectors of the given templates; unknown IDs are missing from the result. The
// vectors come back as stored (float16, normalised by Qdrant for the cosine distance).
func (c *Client) TemplatePoints(ctx context.Context, ids []string) (map[string]domain.TemplatePoint, error) {
	req := pointsRequest{IDs: ids, WithVector: []string{vectorText, vectorImage}}
	var resp struct {
		Result []struct {
			ID     string       `json:"id"`
			Vector namedVectors `json:"vector"`
		} `json:"result"`
	}
	if err := c.do(ctx, http.MethodPost, c.path("/points"), req, &resp); err != nil {
		return nil, err
	}
	out := make(map[string]domain.TemplatePoint, len(resp.Result))
	for _, p := range resp.Result {
		out[p.ID] = domain.TemplatePoint{ID: p.ID, Text: p.Vector.Text, Image: p.Vector.Image}
	}
	return out, nil
}

// AllTemplatePoints returns the vectors of all templates indexed with the text model.
func (c *Client) AllTemplatePoints(ctx context.Context, textModel string) ([]domain.TemplatePoint, error) {
	var out []domain.TemplatePoint
	var offset any
	for {
		req := pointsRequest{
			Limit: scrollPage, WithVector: []string{vectorText, vectorImage}, Offset: offset,
			Filter: matching(payloadTextModel, textModel),
		}
		var resp struct {
			Result struct {
				Points []struct {
					ID     string       `json:"id"`
					Vector namedVectors `json:"vector"`
				} `json:"points"`
				Next any `json:"next_page_offset"`
			} `json:"result"`
		}
		if err := c.do(ctx, http.MethodPost, c.path("/points/scroll"), req, &resp); err != nil {
			return nil, err
		}
		for _, p := range resp.Result.Points {
			out = append(out, domain.TemplatePoint{ID: p.ID, Text: p.Vector.Text, Image: p.Vector.Image})
		}
		if offset = resp.Result.Next; offset == nil {
			return out, nil
		}
	}
}

// TemplateNeighbours returns the templates nearest to src (whose models must be set) by text and by screenshot, up
// to depth of each, with both cosines for every one of them.
func (c *Client) TemplateNeighbours(
	ctx context.Context,
	src domain.TemplatePoint,
	depth int,
) ([]domain.TemplateMatch, error) {
	legs := []neighbourLeg{
		{src.Text, vectorText, matching(payloadTextModel, src.TextModel), map[string]float32{}},
		{src.Image, vectorImage, matching(payloadImageModel, src.ImageModel), map[string]float32{}},
	}
	if src.Image == nil {
		legs = legs[:1] // no screenshot: by text only
	}
	for _, leg := range legs {
		leg.filter["must_not"] = []map[string]any{hasID(src.ID)}
		if err := c.score(ctx, leg, leg.filter, depth); err != nil {
			return nil, err
		}
	}
	// A template found by one leg only still needs the other cosine: score just those points.
	for i := range legs {
		if len(legs) == 1 {
			break
		}
		var missing []string
		for id := range legs[1-i].scores {
			if _, ok := legs[i].scores[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) == 0 {
			continue
		}
		only := map[string]any{"must": []map[string]any{hasID(missing...)}}
		if err := c.score(ctx, legs[i], only, len(missing)); err != nil {
			return nil, err
		}
	}
	out := make([]domain.TemplateMatch, 0, len(legs[0].scores))
	for id, text := range legs[0].scores {
		m := domain.TemplateMatch{ID: id, Text: text}
		if len(legs) > 1 {
			m.Image, m.HasImage = legs[1].scores[id]
		}
		out = append(out, m)
	}
	return out, nil
}

// neighbourLeg is one of the two searches of TemplateNeighbours and the cosines it found.
type neighbourLeg struct {
	vector []float32
	using  string
	filter map[string]any
	scores map[string]float32
}

func (c *Client) score(ctx context.Context, leg neighbourLeg, filter map[string]any, limit int) error {
	hits, err := c.run(ctx, queryRequest{Query: leg.vector, Using: leg.using, Limit: limit, Filter: filter})
	if err != nil {
		return err
	}
	for _, h := range hits {
		leg.scores[h.ID] = h.Score
	}
	return nil
}

const scrollPage = 256

// RecommendTemplates returns the templates closest to any of the examples (Qdrant's recommend query, strategy
// best_score, so that every example counts on its own instead of their average), by text and by screenshot, fused by
// reciprocal rank fusion, without the examples themselves.
func (c *Client) RecommendTemplates(
	ctx context.Context,
	examples []string,
	textModel, imageModel string,
	limit int,
) ([]domain.VectorHit, error) {
	q := map[string]any{"recommend": map[string]any{"positive": examples, "strategy": "best_score"}}
	leg := func(using, modelKey, model string) queryRequest {
		f := matching(modelKey, model)
		f["must_not"] = []map[string]any{hasID(examples...)}
		return queryRequest{Query: q, Using: using, Limit: max(limit*fusionDepth, minFusionDepth), Filter: f}
	}
	return c.run(ctx, queryRequest{
		Prefetch: []queryRequest{
			leg(vectorText, payloadTextModel, textModel), leg(vectorImage, payloadImageModel, imageModel),
		},
		Query: map[string]any{"fusion": "rrf"}, Limit: limit,
	})
}

// SetTemplatePayloads replaces the payload (models and filter fields) of existing points; their vectors stay.
func (c *Client) SetTemplatePayloads(ctx context.Context, points []domain.TemplatePoint) error {
	for start := 0; start < len(points); start += payloadBatch {
		ops := make([]map[string]any, 0, payloadBatch)
		for _, p := range points[start:min(start+payloadBatch, len(points))] {
			ops = append(ops, map[string]any{"overwrite_payload": map[string]any{
				fieldPayload: templatePayload(p), fieldPoints: []string{p.ID},
			}})
		}
		err := c.do(ctx, http.MethodPost, c.path("/points/batch?wait=true"), map[string]any{"operations": ops}, nil)
		if err != nil {
			return fmt.Errorf("setting template payloads: %w", err)
		}
	}
	return nil
}

const payloadBatch = 500

// TemplateFacets returns the most frequent values of the filter fields among the templates of the text model.
func (c *Client) TemplateFacets(ctx context.Context, textModel string) (domain.TemplateFacets, error) {
	facet := func(key string, limit int) ([]domain.FacetValue, error) {
		var resp struct {
			Result struct {
				Hits []struct {
					Value any `json:"value"`
					Count int `json:"count"`
				} `json:"hits"`
			} `json:"result"`
		}
		req := map[string]any{fieldKey: key, "limit": limit, "filter": matching(payloadTextModel, textModel)}
		if err := c.do(ctx, http.MethodPost, c.path("/facet"), req, &resp); err != nil {
			return nil, err
		}
		out := make([]domain.FacetValue, 0, len(resp.Result.Hits))
		for _, h := range resp.Result.Hits {
			out = append(out, domain.FacetValue{Value: fmt.Sprint(h.Value), Count: h.Count})
		}
		return out, nil
	}
	var f domain.TemplateFacets
	var err error
	if f.Categories, err = facet(payloadCategories, facetCategories); err != nil {
		return f, err
	}
	if f.Companies, err = facet(payloadCompany, facetCompanies); err != nil {
		return f, err
	}
	if f.Years, err = facet(payloadYear, facetYears); err != nil {
		return f, err
	}
	slices.SortFunc(f.Years, func(a, b domain.FacetValue) int { return strings.Compare(b.Value, a.Value) })
	f.Companies = slices.DeleteFunc(f.Companies, func(v domain.FacetValue) bool { return v.Value == "" })
	return f, nil
}

const (
	facetCategories = 300
	facetCompanies  = 1000 // every sender with a handful of e-mails; the library has about 4,400
	facetYears      = 50
)
