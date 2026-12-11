package service

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
)

type (
	// TextEmbedder turns a query into a vector.
	TextEmbedder interface {
		EmbedText(ctx context.Context, text string) (domain.Embedding, error)
	}
	// VectorSearcher finds the nearest image vectors.
	VectorSearcher interface {
		Search(ctx context.Context, vector []float32, limit int, scope domain.VectorScope) ([]domain.VectorHit, error)
		// Recommend finds the vectors nearest to the stored vectors of the given images (without them).
		Recommend(
			ctx context.Context,
			positive []string,
			limit int,
			scope domain.VectorScope,
		) ([]domain.VectorHit, error)
		// Vectors returns stored vectors; unknown IDs are missing from the result.
		Vectors(ctx context.Context, ids []string) (map[string][]float32, error)
	}
	// ImageLookup loads image metadata for search hits.
	ImageLookup interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error)
	}
	// QueryTranslator turns a query into English, the language the embedding model ranks best. Optional.
	QueryTranslator interface {
		Translate(ctx context.Context, text string) (string, error)
	}
	// Presigner creates time-limited download URLs.
	Presigner interface {
		PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	}
)

// SearchDeps are the dependencies of Search.
type SearchDeps struct {
	Embedder TextEmbedder
	Vectors  VectorSearcher
	Images   ImageLookup
	Blobs    Presigner
	Log      *zap.SugaredLogger
	// Translator is optional: without it (nil) queries are embedded as typed. With it a query is translated first;
	// when the translation fails the original text is used.
	Translator QueryTranslator
	// Model is the embedding model the indexed vectors come from; results of any other model are
	// never shown and a sidecar that serves another model is refused.
	Model string
}

// Search implements text-to-image search.
type Search struct {
	SearchDeps

	presignTTL    time.Duration
	minScore      float32
	relativeScore float32
	similarMin    float32
	cache         *queryCache
}

// NewSearch creates the service. Result URLs stay valid for presignTTL. cfg.MinScore drops hits whose cosine
// similarity is below it: without a cut-off a query always returns the `limit` nearest images, however unrelated
// (0 = off; the right value depends on the model). cfg.RelativeScore drops hits that score less than that fraction
// of the best hit, which keeps a list short when a query has a few clear matches (0 = off). cfg.SimilarMinScore is
// the minimum for [Search.Similar] (0 = off). cfg.CacheSize keeps the embeddings of that many distinct queries
// (0 = off).
func NewSearch(deps SearchDeps, cfg config.Search, presignTTL time.Duration) *Search {
	return &Search{
		SearchDeps:    deps,
		presignTTL:    presignTTL,
		minScore:      float32(cfg.MinScore),
		relativeScore: float32(cfg.RelativeScore),
		similarMin:    float32(cfg.SimilarMinScore),
		cache:         newQueryCache(cfg.CacheSize),
	}
}

const (
	MaxQueryRunes = 500
	MaxHits       = 50
	// MaxFeedback is how many liked and how many unliked images one refinement may name.
	MaxFeedback = 5

	// A refined query is the text vector plus a little of the liked images minus a little of the unliked ones.
	// An image vector is far from a text vector, so equal weights let the image take over the query and the
	// ranking got worse; the weights below come from an offline test on 1,002 photos (README, "Search quality"):
	// one click on a correct hit raised the mean average precision from 0.824 to 0.858.
	likeWeight   = 0.2
	unlikeWeight = 0.1
)

// Hit is one search result.
type Hit struct {
	ImageView

	Score float32
}

// SearchResult is the answer to a query.
type SearchResult struct {
	Query string
	// Translated is the English text the query was searched as; empty when the query was used as typed.
	Translated string
	Model      string
	Hits       []Hit
}

// Refinement is a user's feedback on an earlier result list: images that are "more like this" and images that
// are "less like this".
type Refinement struct {
	Like, Unlike []uuid.UUID
}

// Search finds the images of owner that best match the text.
func (s *Search) Search(ctx context.Context, owner uuid.UUID, query string, limit int) (SearchResult, error) {
	return s.Refine(ctx, owner, query, limit, Refinement{})
}

// Refine finds the images that best match the text, moved a little towards the liked images and away from the
// unliked ones. Without feedback it is Search. Every user searches only their own images; feedback IDs of images that
// are not in the index or belong to someone else are ignored.
func (s *Search) Refine(
	ctx context.Context,
	owner uuid.UUID,
	query string,
	limit int,
	ref Refinement,
) (SearchResult, error) {
	query = strings.TrimSpace(query)
	switch {
	case query == "":
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query must not be empty")
	case utf8.RuneCountInString(query) > MaxQueryRunes:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query is too long")
	case limit < 1 || limit > MaxHits:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	case len(ref.Like) > MaxFeedback || len(ref.Unlike) > MaxFeedback:
		return SearchResult{}, domain.NewError(
			domain.KindInvalid,
			"invalid_input",
			"at most 5 liked and 5 unliked images",
		)
	}

	prepared, cached, err := s.embedQuery(ctx, query)
	if err != nil {
		return SearchResult{}, err
	}
	vector, refined, err := s.refine(ctx, owner, prepared.embedding.Vector, ref)
	if err != nil {
		return SearchResult{}, err
	}

	hits, err := s.Vectors.Search(ctx, vector, limit, s.scope(owner))
	if err != nil {
		return SearchResult{}, s.vectorsUnavailable("vector search failed", err)
	}
	if !cached && prepared.complete {
		s.cache.put(query, prepared) // only a successful search proves the model matches the index
	}
	// A refined vector is no longer a pure text vector, so its scores are on another scale: only the relative
	// cut-off applies.
	hits = s.cutoff(hits, !refined)

	out, err := s.hits(ctx, owner, hits)
	if err != nil {
		return SearchResult{}, err
	}
	return SearchResult{Query: query, Translated: prepared.translated, Model: s.Model, Hits: out}, nil
}

// Similar finds the images that look most like the given one, without it: up to limit neighbours whose cosine
// similarity reaches the similar minimum. The search cut-offs do not apply; image to image scores are on another
// scale.
func (s *Search) Similar(ctx context.Context, owner, id uuid.UUID, limit int) (SearchResult, error) {
	if limit < 1 || limit > MaxHits {
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}
	rows, err := s.Images.GetMany(ctx, []uuid.UUID{id})
	if err != nil {
		return SearchResult{}, err
	}
	if img, ok := rows[id]; !ok || img.Status != domain.StatusIndexed || !ownedBy(img, owner) {
		return SearchResult{}, domain.NewError(domain.KindNotFound, "not_found", "image not found or not indexed yet")
	}
	hits, err := s.Vectors.Recommend(ctx, []string{id.String()}, limit, s.scope(owner))
	if err != nil {
		return SearchResult{}, s.vectorsUnavailable("similar search failed", err)
	}
	// Without the floor the list always fills up to limit, with unrelated images when the library has few like it.
	hits = slices.DeleteFunc(hits, func(h domain.VectorHit) bool { return h.Score < s.similarMin })
	out, err := s.hits(ctx, owner, hits)
	if err != nil {
		return SearchResult{}, err
	}
	return SearchResult{Query: id.String(), Model: s.Model, Hits: out}, nil
}

// recommend returns the viewer's images like any of the examples (which may be someone else's, on a shared board),
// without the examples and above the similarity floor.
func (s *Search) recommend(ctx context.Context, viewer uuid.UUID, examples []uuid.UUID, limit int) ([]Hit, error) {
	rows, err := s.Images.GetMany(ctx, examples)
	if err != nil {
		return nil, err
	}
	// Only indexed images have a vector; Qdrant refuses an example without one.
	ids := make([]string, 0, len(rows))
	for id, img := range rows {
		if img.Status == domain.StatusIndexed {
			ids = append(ids, id.String())
		}
	}
	if len(ids) == 0 {
		return []Hit{}, nil
	}
	hits, err := s.Vectors.Recommend(ctx, ids, limit, s.scope(viewer))
	if err != nil {
		return nil, s.vectorsUnavailable("image recommendation failed", err)
	}
	hits = slices.DeleteFunc(hits, func(h domain.VectorHit) bool { return h.Score < s.similarMin })
	return s.hits(ctx, viewer, hits)
}

// scope restricts a vector search to the indexed model and the owner's images.
func (s *Search) scope(owner uuid.UUID) domain.VectorScope {
	return domain.VectorScope{Model: s.Model, Owner: owner.String()}
}

func (s *Search) vectorsUnavailable(msg string, err error) error {
	s.Log.Errorw(msg, "err", err)
	return domain.NewError(domain.KindUnavailable, "search_unavailable", "the vector search is unavailable").Wrap(err)
}

// refine moves the query vector towards the liked images and away from the unliked ones. It reports whether it
// changed anything.
func (s *Search) refine(
	ctx context.Context,
	owner uuid.UUID,
	query []float32,
	ref Refinement,
) ([]float32, bool, error) {
	if len(ref.Like) == 0 && len(ref.Unlike) == 0 {
		return query, false, nil
	}
	ids, err := s.ownedIDs(ctx, owner, append(slices.Clone(ref.Like), ref.Unlike...))
	if err != nil {
		return nil, false, err
	}
	if len(ids) == 0 {
		return query, false, nil
	}
	stored, err := s.Vectors.Vectors(ctx, ids)
	if err != nil {
		return nil, false, s.vectorsUnavailable("loading the vectors of the feedback images failed", err)
	}
	out := slices.Clone(query)
	changed := false
	for _, group := range []struct {
		ids    []uuid.UUID
		weight float32
	}{{ref.Like, likeWeight}, {ref.Unlike, -unlikeWeight}} {
		var vecs [][]float32
		for _, id := range group.ids {
			if v := stored[id.String()]; len(v) == len(query) {
				vecs = append(vecs, v)
			}
		}
		if len(vecs) == 0 {
			continue
		}
		changed = true
		for _, v := range vecs {
			norm := vectorNorm(v)
			for i := range out {
				out[i] += group.weight * v[i] / norm / float32(len(vecs))
			}
		}
	}
	return out, changed, nil
}

// ownedIDs returns those of ids that are images of owner. Only the owner's images may steer a query: another user's
// vector would leak what their images look like.
func (s *Search) ownedIDs(ctx context.Context, owner uuid.UUID, ids []uuid.UUID) ([]string, error) {
	rows, err := s.Images.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []string
	for id, img := range rows {
		if ownedBy(img, owner) {
			out = append(out, id.String())
		}
	}
	return out, nil
}

func vectorNorm(v []float32) float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return 1
	}
	return float32(math.Sqrt(sum))
}

// hits turns vector hits into results: it keeps the vector store's ranking and leaves out hits without a
// database row (deleted or orphaned), images that are not indexed (e.g. a failed re-index left the old
// vector behind) and, should the vector store's owner field be stale, images of other users.
func (s *Search) hits(ctx context.Context, owner uuid.UUID, found []domain.VectorHit) ([]Hit, error) {
	ids := make([]uuid.UUID, 0, len(found))
	for _, h := range found {
		if id, err := uuid.Parse(h.ID); err == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.Images.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Hit, 0, len(found))
	for _, h := range found {
		id, perr := uuid.Parse(h.ID)
		if perr != nil {
			continue
		}
		img, ok := rows[id]
		if !ok || img.Status != domain.StatusIndexed || !ownedBy(img, owner) {
			continue
		}
		url, serr := s.Blobs.PresignGet(ctx, img.S3Key, s.presignTTL)
		if serr != nil {
			return nil, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
				Wrap(serr)
		}
		out = append(out, Hit{Image: img, URL: url, Score: h.Score})
	}
	return out, nil
}

// preparedQuery is what a text query turns into: the vector, and the English text it was computed from.
type preparedQuery struct {
	embedding  domain.Embedding
	translated string // empty when the vector is that of the query as typed
	complete   bool   // false when the translation failed: the result is not cached, so a later try can succeed
}

// embedQuery returns the embedding of the query (from the cache if possible) and whether it came from there. It
// translates the query first when a translator is set, and refuses an embedding of another model than the indexed
// one.
func (s *Search) embedQuery(ctx context.Context, query string) (preparedQuery, bool, error) {
	prepared, cached := s.cache.get(query)
	if !cached {
		text, translated, complete := s.translate(ctx, query)
		emb, err := s.Embedder.EmbedText(ctx, text)
		if errors.Is(err, domain.ErrPermanent) {
			return prepared, false, domain.NewError(
				domain.KindInvalid,
				"invalid_input",
				"the query could not be processed",
			)
		}
		if err != nil {
			s.Log.Errorw("query embedding failed", "err", err)
			return prepared, false, domain.NewError(
				domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable",
			).Wrap(err)
		}
		prepared = preparedQuery{embedding: emb, translated: translated, complete: complete}
	}
	if prepared.embedding.Model != s.Model {
		s.Log.Errorw(
			"sidecar model differs from the indexed model",
			"sidecar",
			prepared.embedding.Model,
			"expected",
			s.Model,
		)
		return prepared, false, domain.NewError(
			domain.KindUnavailable, "model_changed", "the embedding model changed; restart the service and re-index",
		)
	}
	return prepared, cached, nil
}

// translate returns the text to embed, the translation when it differs from the query (else ""), and whether the
// translation step ran to completion. A failed translation is no error for the search: the query is used as typed.
func (s *Search) translate(ctx context.Context, query string) (string, string, bool) {
	if s.Translator == nil {
		return query, "", true
	}
	english, err := s.Translator.Translate(ctx, query)
	if err != nil {
		if !errors.Is(err, domain.ErrBackendDown) { // an unreachable translator is not worth a line per search
			s.Log.Warnw("query translation failed, searching the query as typed", "err", err)
		}
		return query, "", false
	}
	if strings.EqualFold(english, query) {
		return query, "", true
	}
	return english, english, true
}

// cutoff drops the tail of the (best-first) hits that is too weak to be a match. The minimum score applies only
// when absolute is set (a plain text query).
func (s *Search) cutoff(hits []domain.VectorHit, absolute bool) []domain.VectorHit {
	if len(hits) == 0 {
		return hits
	}
	floor := float32(math.Inf(-1)) // both cut-offs off: keep everything, negative scores included
	if absolute && s.minScore > 0 {
		floor = s.minScore
	}
	if best := hits[0].Score; s.relativeScore > 0 && best > 0 { // a fraction of a negative score lies above it
		floor = max(floor, s.relativeScore*best)
	}
	for i, h := range hits {
		if h.Score < floor {
			return hits[:i]
		}
	}
	return hits
}
