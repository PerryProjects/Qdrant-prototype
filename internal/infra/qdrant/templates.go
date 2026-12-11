package qdrant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
)

// TemplateQuery is a template search: the query embedded by the text model and, for a search that also looks at the
// screenshots, by the image model (nil = text only).
type TemplateQuery struct {
	Text       []float32
	TextModel  string
	Image      []float32
	ImageModel string
	Limit      int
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
	if err = c.createIndex(ctx, payloadTextModel, "keyword"); err != nil {
		return err
	}
	return c.createIndex(ctx, payloadImageModel, "keyword")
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
		pts[i] = map[string]any{
			"id": p.ID, "vector": vectors,
			"payload": map[string]any{payloadTextModel: p.TextModel, payloadImageModel: p.ImageModel},
		}
	}
	return c.do(ctx, http.MethodPut, c.path("/points?wait=true"), map[string]any{"points": pts}, nil)
}

// SearchTemplates finds templates by text, or by text and screenshot: then both lists are merged by reciprocal rank
// fusion, so the score of a hit is a fused rank score, not a cosine.
func (c *Client) SearchTemplates(ctx context.Context, q TemplateQuery) ([]domain.VectorHit, error) {
	text := queryRequest{
		Query: q.Text, Using: vectorText, Limit: q.Limit, Filter: matching(payloadTextModel, q.TextModel),
	}
	if q.Image == nil {
		return c.run(ctx, text)
	}
	// Each list is longer than the result, so that an e-mail ranked well by only one of them can still make it.
	text.Limit = max(q.Limit*fusionDepth, minFusionDepth)
	image := queryRequest{
		Query: q.Image, Using: vectorImage, Limit: text.Limit, Filter: matching(payloadImageModel, q.ImageModel),
	}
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
