package service

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"image"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
)

type (
	// DocumentEmbedder embeds texts (queries and documents alike) with the multilingual text model.
	DocumentEmbedder interface {
		EmbedDocuments(ctx context.Context, texts []string) (domain.EmbeddingBatch, error)
	}
	// TemplateVectors finds template vectors.
	TemplateVectors interface {
		SearchTemplates(ctx context.Context, q qdrant.TemplateQuery) ([]domain.VectorHit, error)
		TemplatePoints(ctx context.Context, ids []string) (map[string]domain.TemplatePoint, error)
		TemplateNeighbours(ctx context.Context, src domain.TemplatePoint, depth int) ([]domain.TemplateMatch, error)
		RecommendTemplates(
			ctx context.Context,
			examples []string,
			textModel, imageModel string,
			limit int,
		) ([]domain.VectorHit, error)
		TemplateFacets(ctx context.Context, textModel string) (domain.TemplateFacets, error)
	}
	// TemplateLookup loads templates for search hits.
	TemplateLookup interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.EmailTemplate, error)
		Get(ctx context.Context, id uuid.UUID) (domain.EmailTemplate, error)
		Groups(ctx context.Context) ([]domain.TemplateGroup, error)
		GroupMembers(ctx context.Context, group, limit, offset int) ([]domain.EmailTemplate, int64, error)
		Duplicates(ctx context.Context, limit, offset int) ([][]domain.EmailTemplate, int64, error)
	}
)

// TemplateDeps are the dependencies of Templates.
type TemplateDeps struct {
	Docs      DocumentEmbedder
	DocModel  string // the text model the template vectors come from
	Vectors   TemplateVectors
	Templates TemplateLookup
	Blobs     Presigner
	// Images embeds the query for the screenshot vectors (translation, cache and model check of the image search).
	Images *Search
	// ImageEmbedder embeds an uploaded picture for a search by image.
	ImageEmbedder ImageEmbedder
	Log           *zap.SugaredLogger
}

// Templates implements the search in the shared e-mail template library.
type Templates struct {
	TemplateDeps

	presignTTL time.Duration
}

// NewTemplates creates the service; screenshot URLs stay valid for presignTTL.
func NewTemplates(deps TemplateDeps, presignTTL time.Duration) *Templates {
	return &Templates{TemplateDeps: deps, presignTTL: presignTTL}
}

// TemplateHit is one template of a result list. Score is a cosine for a text-only search and a fused rank score
// otherwise.
type TemplateHit struct {
	Template      domain.EmailTemplate
	ScreenshotURL string // "" when there is no screenshot
	Score         float32
	// Similarity to the template the list is about (similar templates only).
	Similarity *domain.TemplateMatch
	// Variants is how many near-duplicates of the template a search left out (shown once, as the best ranked).
	Variants int
}

// TemplateResult is the answer to a template search.
type TemplateResult struct {
	Query string
	// Visual reports whether the screenshots were searched too.
	Visual bool
	Hits   []TemplateHit
}

// Search finds the templates that best match the query (German or English). With visual the screenshots are searched
// too ("dark design with a big product photo"), and both rankings are fused.
func (t *Templates) Search(
	ctx context.Context,
	query string,
	limit int,
	visual bool,
	filter domain.TemplateFilter,
) (TemplateResult, error) {
	query = strings.TrimSpace(query)
	switch {
	case query == "":
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query must not be empty")
	case utf8.RuneCountInString(query) > MaxQueryRunes:
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query is too long")
	case limit < 1 || limit > MaxHits:
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}
	docs, err := t.Docs.EmbedDocuments(ctx, []string{query})
	if err == nil && docs.Items[0].Err != nil {
		err = docs.Items[0].Err
	}
	if err != nil {
		if errors.Is(err, domain.ErrPermanent) {
			return TemplateResult{}, domain.NewError(
				domain.KindInvalid,
				"invalid_input",
				"the query could not be processed",
			)
		}
		t.Log.Errorw("template query embedding failed", "err", err)
		return TemplateResult{}, domain.NewError(
			domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable",
		).Wrap(err)
	}
	if docs.Model != t.DocModel {
		return TemplateResult{}, domain.NewError(
			domain.KindUnavailable, "model_changed", "the text model changed; restart the service and re-index",
		)
	}
	q := qdrant.TemplateQuery{
		Text: docs.Items[0].Vector, TextModel: t.DocModel, Limit: limit * collapseDepth, Filter: filter,
	}
	if visual {
		prepared, _, perr := t.Images.embedQuery(ctx, query)
		if perr != nil {
			return TemplateResult{}, perr
		}
		q.Image, q.ImageModel = prepared.embedding.Vector, t.Images.Model
	}
	hits, err := t.search(ctx, q, limit)
	if err != nil {
		return TemplateResult{}, err
	}
	return TemplateResult{Query: query, Visual: visual, Hits: hits}, nil
}

// Get returns one template with its screenshot URL.
func (t *Templates) Get(ctx context.Context, id uuid.UUID) (TemplateHit, error) {
	tpl, err := t.Templates.Get(ctx, id)
	if err != nil {
		return TemplateHit{}, err
	}
	url, err := t.screenshotURL(ctx, tpl)
	if err != nil {
		return TemplateHit{}, err
	}
	return TemplateHit{Template: tpl, ScreenshotURL: url}, nil
}

func (t *Templates) hits(ctx context.Context, found []domain.VectorHit) ([]TemplateHit, error) {
	ids := make([]uuid.UUID, 0, len(found))
	for _, h := range found {
		if id, err := uuid.Parse(h.ID); err == nil {
			ids = append(ids, id)
		}
	}
	rows, err := t.Templates.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]TemplateHit, 0, len(found))
	for _, h := range found {
		id, _ := uuid.Parse(h.ID)
		tpl, ok := rows[id]
		if !ok {
			continue // deleted since it was indexed
		}
		url, uerr := t.screenshotURL(ctx, tpl)
		if uerr != nil {
			return nil, uerr
		}
		out = append(out, TemplateHit{Template: tpl, ScreenshotURL: url, Score: h.Score})
	}
	return out, nil
}

func (t *Templates) screenshotURL(ctx context.Context, tpl domain.EmailTemplate) (string, error) {
	if tpl.ScreenshotKey == "" {
		return "", nil
	}
	url, err := t.Blobs.PresignGet(ctx, tpl.ScreenshotKey, t.presignTTL)
	if err != nil {
		return "", domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
			Wrap(err)
	}
	return url, nil
}

// Similar returns the templates most like the given one by text and screenshot, the most similar first, each with
// its similarity to it.
func (t *Templates) Similar(ctx context.Context, id uuid.UUID, limit int) (TemplateResult, error) {
	if limit < 1 || limit > MaxHits {
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}
	pts, err := t.points(ctx, id)
	if err != nil {
		return TemplateResult{}, err
	}
	src := pts[0]
	src.TextModel, src.ImageModel = t.DocModel, t.Images.Model
	matches, err := t.Vectors.TemplateNeighbours(ctx, src, max(limit*neighbourDepth, minNeighbours))
	if err != nil {
		t.Log.Errorw("similar templates failed", "err", err)
		return TemplateResult{}, errVectors(err)
	}
	slices.SortFunc(matches, func(a, b domain.TemplateMatch) int { return cmp.Compare(b.Score(), a.Score()) })
	matches = matches[:min(limit, len(matches))]
	found := make([]domain.VectorHit, len(matches))
	byID := make(map[string]*domain.TemplateMatch, len(matches))
	for i := range matches {
		found[i] = domain.VectorHit{ID: matches[i].ID, Score: matches[i].Score()}
		byID[matches[i].ID] = &matches[i]
	}
	hits, err := t.hits(ctx, found)
	if err != nil {
		return TemplateResult{}, err
	}
	for i := range hits {
		hits[i].Similarity = byID[hits[i].Template.ID.String()]
	}
	return TemplateResult{Query: id.String(), Visual: src.Image != nil, Hits: hits}, nil
}

// Compare returns how similar two templates are.
func (t *Templates) Compare(ctx context.Context, a, b uuid.UUID) (domain.TemplateMatch, error) {
	pts, err := t.points(ctx, a, b)
	if err != nil {
		return domain.TemplateMatch{}, err
	}
	m := domain.TemplateMatch{ID: b.String(), Text: Cosine(pts[0].Text, pts[1].Text)}
	if pts[0].Image != nil && pts[1].Image != nil {
		m.Image, m.HasImage = Cosine(pts[0].Image, pts[1].Image), true
	}
	return m, nil
}

// points returns the stored vectors of the templates, in the order of ids.
func (t *Templates) points(ctx context.Context, ids ...uuid.UUID) ([]domain.TemplatePoint, error) {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = id.String()
	}
	found, err := t.Vectors.TemplatePoints(ctx, keys)
	if err != nil {
		t.Log.Errorw("loading template vectors failed", "err", err)
		return nil, errVectors(err)
	}
	out := make([]domain.TemplatePoint, len(ids))
	for i, k := range keys {
		p, ok := found[k]
		if !ok {
			return nil, domain.NewError(domain.KindNotFound, "not_found", "template not found or not indexed yet")
		}
		out[i] = p
	}
	return out, nil
}

func errVectors(err error) error {
	return domain.NewError(domain.KindUnavailable, "search_unavailable", "the vector search is unavailable").Wrap(err)
}

// Cosine is the cosine similarity of two vectors (0 when one is zero or their lengths differ).
func Cosine(a, b []float32) float32 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return float32(dot / math.Sqrt(na*nb))
}

const (
	neighbourDepth = 4 // each candidate list (text, screenshot) is this many times the result
	minNeighbours  = 50
)

// TemplateGroupOverview is a group of similar templates with its most typical members.
type TemplateGroupOverview struct {
	Group    domain.TemplateGroup
	Examples []TemplateHit
}

const groupExamples = 4

// Groups returns the groups of the last analysis, largest first (none before the first analysis).
func (t *Templates) Groups(ctx context.Context) ([]TemplateGroupOverview, error) {
	groups, err := t.Templates.Groups(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TemplateGroupOverview, len(groups))
	for i, g := range groups {
		// ponytail: one query per group; fine for the few dozen groups of an analysis.
		members, _, merr := t.Templates.GroupMembers(ctx, g.ID, groupExamples, 0)
		if merr != nil {
			return nil, merr
		}
		hits, herr := t.toHits(ctx, members, func(e domain.EmailTemplate) float32 { return e.GroupScore })
		if herr != nil {
			return nil, herr
		}
		out[i] = TemplateGroupOverview{Group: g, Examples: hits}
	}
	return out, nil
}

// GroupMembers returns a page of a group's templates, the most typical first (Score = closeness to the centre), and
// the group's size.
func (t *Templates) GroupMembers(ctx context.Context, group, limit, offset int) ([]TemplateHit, int64, error) {
	if err := checkPage(limit, offset); err != nil {
		return nil, 0, err
	}
	members, total, err := t.Templates.GroupMembers(ctx, group, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	hits, err := t.toHits(ctx, members, func(e domain.EmailTemplate) float32 { return e.GroupScore })
	return hits, total, err
}

// Duplicates returns a page of the near-duplicate groups (Score = similarity to the closest other member) and how
// many groups there are.
func (t *Templates) Duplicates(ctx context.Context, limit, offset int) ([][]TemplateHit, int64, error) {
	if err := checkPage(limit, offset); err != nil {
		return nil, 0, err
	}
	groups, total, err := t.Templates.Duplicates(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	out := make([][]TemplateHit, len(groups))
	for i, g := range groups {
		if out[i], err = t.toHits(
			ctx,
			g,
			func(e domain.EmailTemplate) float32 { return e.DuplicateScore },
		); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

func checkPage(limit, offset int) error {
	if limit < 1 || limit > MaxHits || offset < 0 {
		return domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50, offset >= 0")
	}
	return nil
}

func (t *Templates) toHits(
	ctx context.Context,
	ts []domain.EmailTemplate,
	score func(domain.EmailTemplate) float32,
) ([]TemplateHit, error) {
	out := make([]TemplateHit, len(ts))
	for i, tpl := range ts {
		url, err := t.screenshotURL(ctx, tpl)
		if err != nil {
			return nil, err
		}
		out[i] = TemplateHit{Template: tpl, ScreenshotURL: url, Score: score(tpl)}
	}
	return out, nil
}

// collapseDepth: a search asks for this many times the result, so that enough remain once near-duplicates are folded.
const collapseDepth = 2

// search runs a template query and folds near-duplicates (the same e-mail or a variant of it) into their best ranked
// one, up to limit hits.
func (t *Templates) search(ctx context.Context, q qdrant.TemplateQuery, limit int) ([]TemplateHit, error) {
	found, err := t.Vectors.SearchTemplates(ctx, q)
	if err != nil {
		t.Log.Errorw("template search failed", "err", err)
		return nil, errVectors(err)
	}
	hits, err := t.hits(ctx, found)
	if err != nil {
		return nil, err
	}
	return collapse(hits, limit, nil), nil
}

// collapse keeps the first hit of each near-duplicate group (counting the others as its Variants), drops hits whose
// group is in skip and returns at most limit.
func collapse(hits []TemplateHit, limit int, skip map[uuid.UUID]bool) []TemplateHit {
	out := make([]TemplateHit, 0, min(limit, len(hits)))
	first := map[uuid.UUID]int{}
	for _, h := range hits {
		key := h.Template.DuplicateGroup
		if key == uuid.Nil {
			key = h.Template.ID
		}
		if skip[key] {
			continue
		}
		if i, seen := first[key]; seen {
			out[i].Variants++
			continue
		}
		if len(out) == limit {
			continue // keep counting the variants of the hits already in
		}
		first[key] = len(out)
		out = append(out, h)
	}
	return out
}

// SearchByImage finds the templates whose screenshot looks like the picture (a screenshot of an e-mail or any image).
// A screenshot taller than wide is cut to its top square, as the templates were indexed.
func (t *Templates) SearchByImage(
	ctx context.Context,
	picture []byte,
	limit int,
	filter domain.TemplateFilter,
) (TemplateResult, error) {
	if limit < 1 || limit > MaxHits {
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(picture))
	if err != nil {
		return TemplateResult{}, domain.NewError(domain.KindUnsupported, "unsupported_media_type",
			"the picture must be a PNG, JPEG or GIF image")
	}
	if cfg.Height*tallRatioDen > cfg.Width*tallRatioNum {
		if picture, err = TopOfScreenshot(picture); err != nil {
			return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the picture is damaged")
		}
	}
	emb, err := t.ImageEmbedder.EmbedImages(ctx, [][]byte{picture})
	if err == nil && emb.Items[0].Err != nil {
		err = emb.Items[0].Err
	}
	switch {
	case errors.Is(err, domain.ErrPermanent):
		return TemplateResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the picture could not be read")
	case err != nil:
		t.Log.Errorw("picture embedding failed", "err", err)
		return TemplateResult{}, domain.NewError(
			domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable",
		).Wrap(err)
	case emb.Model != t.Images.Model:
		return TemplateResult{}, domain.NewError(
			domain.KindUnavailable, "model_changed", "the image model changed; restart the service and re-index",
		)
	}
	hits, err := t.search(ctx, qdrant.TemplateQuery{
		Image: emb.Items[0].Vector, ImageModel: t.Images.Model, Limit: limit * collapseDepth, Filter: filter,
	}, limit)
	if err != nil {
		return TemplateResult{}, err
	}
	return TemplateResult{Visual: true, Hits: hits}, nil
}

// A picture is a screenshot to cut when it is more than tallRatioNum/tallRatioDen times as tall as wide.
const (
	tallRatioNum = 4
	tallRatioDen = 3
)

// Facets returns the values the filters offer.
func (t *Templates) Facets(ctx context.Context) (domain.TemplateFacets, error) {
	f, err := t.Vectors.TemplateFacets(ctx, t.DocModel)
	if err != nil {
		t.Log.Errorw("template facets failed", "err", err)
		return f, errVectors(err)
	}
	return f, nil
}

// Recommend returns templates like the examples (each example counts on its own), without the examples and without
// near-duplicates of them, near-duplicates folded.
func (t *Templates) Recommend(ctx context.Context, examples []uuid.UUID, limit int) ([]TemplateHit, error) {
	if len(examples) == 0 {
		return []TemplateHit{}, nil
	}
	rows, err := t.Templates.GetMany(ctx, examples)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	skip := map[uuid.UUID]bool{}
	for id, r := range rows {
		skip[id] = true
		if r.Status == domain.StatusIndexed { // only indexed templates have vectors; Qdrant refuses others
			ids = append(ids, id.String())
		}
		if r.DuplicateGroup != uuid.Nil {
			skip[r.DuplicateGroup] = true
		}
	}
	if len(ids) == 0 {
		return []TemplateHit{}, nil
	}
	found, err := t.Vectors.RecommendTemplates(ctx, ids, t.DocModel, t.Images.Model, limit*collapseDepth)
	if err != nil {
		t.Log.Errorw("template recommendation failed", "err", err)
		return nil, errVectors(err)
	}
	hits, err := t.hits(ctx, found)
	if err != nil {
		return nil, err
	}
	return collapse(hits, limit, skip), nil
}
