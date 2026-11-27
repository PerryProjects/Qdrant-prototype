package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/cache"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
	"github.com/perryprojects/qdrant-prototype/internal/infra/qdrant"
	"go.uber.org/zap"
)

// Collaborators of the search use case.
type (
	TextEmbedder interface {
		EmbedText(ctx context.Context, text string) (embedding.Result, error)
	}
	VectorSearcher interface {
		Search(ctx context.Context, vector []float32, limit int, model string) ([]qdrant.Hit, error)
	}
	ImageLookup interface {
		GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.Image, error)
	}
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
	presignTTL time.Duration
	queries    *cache.Cache[embedding.Result]
}

// SearchOption configures NewSearch.
type SearchOption func(*Search)

// WithSearchPresignTTL sets how long result URLs stay valid (default 15 minutes).
func WithSearchPresignTTL(d time.Duration) SearchOption { return func(s *Search) { s.presignTTL = d } }

// WithQueryCache caches the embeddings of recent queries (size entries, each valid for ttl). Identical
// concurrent queries share one sidecar call.
func WithQueryCache(size int, ttl time.Duration) SearchOption {
	return func(s *Search) {
		if size > 0 {
			s.queries = cache.New[embedding.Result](size, ttl)
		}
	}
}

// NewSearch creates the service.
func NewSearch(deps SearchDeps, opts ...SearchOption) *Search {
	s := &Search{SearchDeps: deps, presignTTL: 15 * time.Minute}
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

	emb, err := s.embed(ctx, query)
	if errors.Is(err, embedding.ErrInvalidInput) {
		return SearchResult{}, domain.NewError(domain.KindInvalid, "invalid_input", "the query could not be processed")
	}
	if err != nil {
		s.Log.Errorw("query embedding failed", "err", err)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "embedding_unavailable", "the embedding service is unavailable").Wrap(err)
	}
	if emb.Model != s.Model {
		s.Log.Errorw("sidecar model differs from the indexed model", "sidecar", emb.Model, "expected", s.Model)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "model_changed", "the embedding model changed; restart the service and re-index")
	}

	hits, err := s.Vectors.Search(ctx, emb.Embedding, limit, s.Model)
	if err != nil {
		s.Log.Errorw("vector search failed", "err", err)
		return SearchResult{}, domain.NewError(domain.KindUnavailable, "search_unavailable", "the vector search is unavailable").Wrap(err)
	}

	ids := make([]uuid.UUID, 0, len(hits))
	for _, h := range hits {
		if id, err := uuid.Parse(h.ID); err == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.Images.GetMany(ctx, ids)
	if err != nil {
		return SearchResult{}, err
	}
	out := SearchResult{Query: query, Model: s.Model, Hits: make([]Hit, 0, len(hits))}
	for _, h := range hits { // keep the vector store's ranking
		id, err := uuid.Parse(h.ID)
		if err != nil {
			continue
		}
		img, ok := rows[id]
		if !ok {
			continue // vector without a database row (deleted/orphaned): not shown
		}
		url, err := s.Blobs.PresignGet(ctx, img.S3Key, s.presignTTL)
		if err != nil {
			return SearchResult{}, domain.NewError(domain.KindUnavailable, "storage_unavailable", "could not create a download URL").Wrap(err)
		}
		out.Hits = append(out.Hits, Hit{ImageView: ImageView{Image: img, URL: url}, Score: h.Score})
	}
	return out, nil
}

func (s *Search) embed(ctx context.Context, query string) (embedding.Result, error) {
	load := func(ctx context.Context) (embedding.Result, error) { return s.Embedder.EmbedText(ctx, query) }
	if s.queries == nil {
		return load(ctx)
	}
	return s.queries.GetOrLoad(ctx, strings.Join(strings.Fields(query), " "), load)
}
