package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
)

type (
	// TextEmbedder turns a query into a vector.
	TextEmbedder interface {
		EmbedText(ctx context.Context, text string) (embedding.Result, error)
	}
	// VectorSearcher finds the nearest image vectors.
	VectorSearcher interface {
		Search(ctx context.Context, vector []float32, limit int, model string) ([]qdrant.Hit, error)
	}
	// ImageLookup loads image metadata for search hits.
	ImageLookup interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error)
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
	cache         *queryCache
}

// SearchOption configures NewSearch.
type SearchOption func(*Search)

// WithSearchPresignTTL sets how long result URLs stay valid (default 15 minutes).
func WithSearchPresignTTL(d time.Duration) SearchOption { return func(s *Search) { s.presignTTL = d } }

// WithMinScore drops hits whose cosine similarity is below floor. Without a cut-off a query always returns
// the `limit` nearest images, however unrelated (default 0 = off; the right value depends on the model).
func WithMinScore(floor float32) SearchOption { return func(s *Search) { s.minScore = floor } }

// WithRelativeScore drops hits that score less than ratio times the best hit (0..1, default 0 = off). It
// keeps a result list short when a query has a few clear matches.
func WithRelativeScore(ratio float32) SearchOption {
	return func(s *Search) { s.relativeScore = ratio }
}

// WithQueryCache keeps the embeddings of the last `size` distinct queries (default 0 = off).
func WithQueryCache(size int) SearchOption { return func(s *Search) { s.cache = newQueryCache(size) } }

// NewSearch creates the service.
func NewSearch(deps SearchDeps, opts ...SearchOption) *Search {
	s := &Search{SearchDeps: deps, presignTTL: defaultPresignTTL}
	for _, o := range opts {
		o(s)
	}
	return s
}

const (
	MaxQueryRunes = 500
	MaxHits       = 50
)

// Hit is one search result.
type Hit struct {
	ImageView

	Score float32
}

// SearchResult is the answer to a query.
type SearchResult struct {
	Query string
	Model string
	Hits  []Hit
}

// Search finds the images that best match the text.
func (s *Search) Search(ctx context.Context, query string, limit int) (SearchResult, error) {
	query = strings.TrimSpace(query)
	switch {
	case query == "":
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query must not be empty")
	case utf8.RuneCountInString(query) > MaxQueryRunes:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query is too long")
	case limit < 1 || limit > MaxHits:
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "limit must be between 1 and 50")
	}

	emb, cached, err := s.embedQuery(ctx, query)
	if err != nil {
		return SearchResult{}, err
	}

	hits, err := s.Vectors.Search(ctx, emb.Embedding, limit, s.Model)
	if err != nil {
		s.Log.Errorw("vector search failed", "err", err)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "search_unavailable", "the vector search is unavailable").
			Wrap(err)
	}

	if !cached {
		s.cache.put(query, emb) // only a successful search proves the model matches the index
	}
	hits = s.cutoff(hits)

	ids := make([]uuid.UUID, 0, len(hits))
	for _, h := range hits {
		if id, perr := uuid.Parse(h.ID); perr == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.Images.GetMany(ctx, ids)
	if err != nil {
		return SearchResult{}, err
	}
	out := SearchResult{Query: query, Model: s.Model, Hits: make([]Hit, 0, len(hits))}
	for _, h := range hits { // keep the vector store's ranking
		id, perr := uuid.Parse(h.ID)
		if perr != nil {
			continue
		}
		img, ok := rows[id]
		if !ok {
			continue // vector without a database row (deleted/orphaned): not shown
		}
		if img.Status != domain.StatusIndexed {
			continue // e.g. a failed re-index left the old vector behind; only indexed images are found
		}
		var url string
		if url, err = s.Blobs.PresignGet(ctx, img.S3Key, s.presignTTL); err != nil {
			return SearchResult{}, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").
				Wrap(err)
		}
		out.Hits = append(out.Hits, Hit{Image: img, URL: url, Score: h.Score})
	}
	return out, nil
}

// embedQuery returns the embedding of the query (from the cache if possible) and whether it came from there.
// It refuses an embedding of another model than the indexed one.
func (s *Search) embedQuery(ctx context.Context, query string) (embedding.Result, bool, error) {
	emb, cached := s.cache.get(query)
	if !cached {
		var err error
		emb, err = s.Embedder.EmbedText(ctx, query)
		if errors.Is(err, embedding.ErrInvalidInput) {
			return emb, false, domain.NewError(domain.KindInvalid, "invalid_input", "the query could not be processed")
		}
		if err != nil {
			s.Log.Errorw("query embedding failed", "err", err)
			return emb, false, domain.NewError(
				domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable",
			).Wrap(err)
		}
	}
	if emb.Model != s.Model {
		s.Log.Errorw("sidecar model differs from the indexed model", "sidecar", emb.Model, "expected", s.Model)
		return emb, false, domain.NewError(
			domain.KindUnavailable, "model_changed", "the embedding model changed; restart the service and re-index",
		)
	}
	return emb, cached, nil
}

// cutoff drops the tail of the (best-first) hits that is too weak to be a match.
func (s *Search) cutoff(hits []qdrant.Hit) []qdrant.Hit {
	if len(hits) == 0 {
		return hits
	}
	floor := float32(math.Inf(-1)) // both cut-offs off: keep everything, negative scores included
	if s.minScore > 0 {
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
